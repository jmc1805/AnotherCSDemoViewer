package webserver

import crand "crypto/rand"

// randReader backs job ids (uuid4, as app.py's str(uuid.uuid4())).
var randReader = crand.Reader
