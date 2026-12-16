package webserver

import crand "crypto/rand"

// randReader backs job ids (random UUIDv4 strings).
var randReader = crand.Reader
