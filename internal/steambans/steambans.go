// Package steambans reads players' ban status from the Steam Web API and keeps
// it in analysis_data/ban_status.json, so the Overwatch analysis has labels it
// did not have to guess: an account banned AFTER a match is the closest thing
// a local corpus has to a confirmed cheater in that match.
//
// It is the one place the app sends anything off the machine for analysis:
// the SteamIDs of the players in the user's demos, to Valve's own API, with
// the user's own API key, and only when the user asks (the Overwatch
// dashboard's "Check ban status" button). Nothing else is sent.
//
// Two uses, deliberately different:
//
//   - Any ban keeps a player out of the clean baseline (label "banned",
//     applied only when the player has no manual label). A ban before the
//     match, or in another game, still means the account is not a safe
//     example of a clean player.
//   - Only a ban dated on or after a match makes that player-match a positive
//     when validating the Overwatch scoring. Steam reports days since the LAST
//     ban only, so an old ban followed by nothing is "before" every match
//     after it, and is left out of validation on both sides.
package steambans

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FileName is the store's name inside analysis_data.
const FileName = "ban_status.json"

// Label is the label a banned, otherwise unlabelled player gets.
const Label = "banned"

// DefaultBaseURL is Valve's endpoint; tests point a Client elsewhere.
const DefaultBaseURL = "https://api.steampowered.com/ISteamUser/GetPlayerBans/v1/"

// batchSize is the most SteamIDs GetPlayerBans takes in one request.
const batchSize = 100

// Info is one account's ban status as of Checked (unix seconds).
type Info struct {
	VACBans          int   `json:"vac_bans"`
	GameBans         int   `json:"game_bans"`
	DaysSinceLastBan int   `json:"days_since_last_ban"`
	CommunityBanned  bool  `json:"community_banned"`
	Checked          int64 `json:"checked"`
}

// Banned is true for any VAC or game ban (Overwatch bans are game bans).
// A community ban is a trading/chat matter and does not count.
func (i Info) Banned() bool { return i.VACBans > 0 || i.GameBans > 0 }

// LastBanEpoch is when the most recent ban was issued, to the day.
func (i Info) LastBanEpoch() int64 { return i.Checked - int64(i.DaysSinceLastBan)*86400 }

// BannedAfter is true when the last ban came on or after epoch. One day of
// slack: DaysSinceLastBan counts whole days, so a ban the evening after an
// afternoon match can read as the same day.
func (i Info) BannedAfter(epoch int64) bool {
	return i.Banned() && i.LastBanEpoch() >= epoch-86400
}

// Load reads the store; a missing file is an empty store, not an error.
func Load(path string) (map[string]Info, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Info{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]Info{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Save writes the store atomically.
func Save(path string, m map[string]Info) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Client asks the Steam Web API.
type Client struct {
	Key     string
	BaseURL string // DefaultBaseURL when empty
	HTTP    *http.Client
	Now     func() time.Time
}

type apiResponse struct {
	Players []struct {
		SteamID          string `json:"SteamId"`
		CommunityBanned  bool   `json:"CommunityBanned"`
		NumberOfVACBans  int    `json:"NumberOfVACBans"`
		DaysSinceLastBan int    `json:"DaysSinceLastBan"`
		NumberOfGameBans int    `json:"NumberOfGameBans"`
	} `json:"players"`
}

// Fetch returns the ban status of ids, in batches of 100. An ID the API does
// not return (a malformed or deleted account) is simply absent. A request
// that fails stops the fetch and returns what was gathered so far with the
// error, so a partial run is still worth saving.
func (c *Client) Fetch(ctx context.Context, ids []string) (map[string]Info, error) {
	if strings.TrimSpace(c.Key) == "" {
		return nil, errors.New("no Steam Web API key set")
	}
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	uniq := map[string]bool{}
	var list []string
	for _, id := range ids {
		if isSteamID64(id) && !uniq[id] {
			uniq[id] = true
			list = append(list, id)
		}
	}
	sort.Strings(list)
	out := map[string]Info{}
	for start := 0; start < len(list); start += batchSize {
		end := min(start+batchSize, len(list))
		q := url.Values{"key": {c.Key}, "steamids": {strings.Join(list[start:end], ",")}}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?"+q.Encode(), nil)
		if err != nil {
			return out, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return out, redactKey(err, c.Key)
		}
		var body apiResponse
		decErr := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
			return out, errors.New("the Steam Web API rejected the key (HTTP " + fmt.Sprint(resp.StatusCode) + ")")
		case resp.StatusCode != http.StatusOK:
			return out, errors.New("the Steam Web API answered HTTP " + fmt.Sprint(resp.StatusCode))
		case decErr != nil:
			return out, fmt.Errorf("unreadable Steam Web API answer: %w", decErr)
		}
		checked := now().Unix()
		for _, p := range body.Players {
			out[p.SteamID] = Info{
				VACBans: p.NumberOfVACBans, GameBans: p.NumberOfGameBans,
				DaysSinceLastBan: p.DaysSinceLastBan, CommunityBanned: p.CommunityBanned,
				Checked: checked,
			}
		}
	}
	return out, nil
}

// isSteamID64 accepts the 17-digit individual-account IDs the demos carry
// (and nothing a bot or a malformed row could put in the URL).
func isSteamID64(s string) bool {
	if len(s) != 17 || !strings.HasPrefix(s, "7656119") {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// redactKey keeps the API key out of an error that quotes the URL.
func redactKey(err error, key string) error {
	if key == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "<key>"))
}
