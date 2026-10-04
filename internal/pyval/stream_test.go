package pyval

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cs2viewer/demoinfocs/internal/testutil/oracle"
)

// The text below is shaped like cmd/parser output (Go's encoder escapes <>&
// and writes integral floats without ".0"), plus literals Python's loads/
// dumps round trip normalises. The oracle is that round trip itself.
const streamSample = `{"mapName":"de_dust2","mode":"mm","timestamp":"20260612_2220",
 "kills":[{"tick":1,"x":-0,"y":1.50,"z":1e5,"w":1E+300,"n":"\u003cscript\u003e \u0026 é 😀","f":0.1,"b":true,"nil":null}],
 "empty":{},"list":[],"nested":[[1,[2,{}]],{"a":[]}],
 "chunkIndexV2":[{"file":"C:\\tmp\\x_chunks\\ticks_chunk_000.bin.br","start":0,"end":12.0}]}`

func TestReencodeMatchesPythonRoundTrip(t *testing.T) {
	script := `
import json, sys
data = json.loads(sys.stdin.buffer.read().decode('utf-8'))
full = json.dumps(data)
data.pop('mode', None); data.pop('timestamp', None)
for e in data['chunkIndexV2']:
    e['file'] = '/chunks/m/' + e['file'].replace('\\', '/').split('/')[-1]
sys.stdout.buffer.write(json.dumps([full, json.dumps(data)]).encode())
`
	out := oracle.Output(t, script+"\x00"+streamSample)
	var want []string
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}

	var full strings.Builder
	w := bufio.NewWriter(&full)
	dec := json.NewDecoder(strings.NewReader(streamSample))
	dec.UseNumber()
	if err := Reencode(dec, w); err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if full.String() != want[0] {
		t.Errorf("Reencode:\n go %s\n py %s", full.String(), want[0])
	}

	var edited strings.Builder
	w = bufio.NewWriter(&edited)
	dec = json.NewDecoder(strings.NewReader(streamSample))
	dec.UseNumber()
	err := ReencodeObject(dec, w, map[string]bool{"mode": true, "timestamp": true},
		map[string]func(any) (any, error){"chunkIndexV2": func(v any) (any, error) {
			for _, e := range v.([]any) {
				d := e.(*Dict)
				f := strings.ReplaceAll(Str(d.GetOr("file", "")), `\`, "/")
				d.Set("file", "/chunks/m/"+f[strings.LastIndex(f, "/")+1:])
			}
			return v, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if edited.String() != want[1] {
		t.Errorf("ReencodeObject:\n go %s\n py %s", edited.String(), want[1])
	}
}
