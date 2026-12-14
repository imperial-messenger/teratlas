package scan

import "net/http"

// SetTransport は、試験用に、HTTPSource の通り道（ネットワークの代わり）を差し替える。
func SetTransport(h *HTTPSource, rt http.RoundTripper) { h.client = &http.Client{Transport: rt} }
