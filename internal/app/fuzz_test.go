package app

import (
	"net/http"
	"testing"
)

func FuzzParseTraceparent(f *testing.F) {
	f.Add("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	f.Add("00-00000000000000000000000000000000-00f067aa0ba902b7-01")
	f.Add("garbage")
	f.Fuzz(func(t *testing.T, v string) {
		traceID, spanID, ok := parseTraceparent(v)
		if ok && (len(traceID) != 32 || len(spanID) != 16) {
			t.Fatalf("accepted malformed traceparent %q -> %q %q", v, traceID, spanID)
		}
	})
}

func FuzzParseSignedSessionToken(f *testing.F) {
	f.Add("airu1.eyJ1IjoiYWRtaW4ifQ.deadbeef")
	f.Add("airu1..")
	f.Add("airu1.a.b.c")
	f.Fuzz(func(t *testing.T, token string) {
		_, _ = parseSignedSessionToken([]byte("test-secret-0123456789abcdef0123456789"), token)
	})
}

func FuzzExtractAPIKey(f *testing.F) {
	f.Add("Bearer airu_abc", "ignored", "ignored")
	f.Add("Basic xyz", "airu_xyz", "")
	f.Add("", "", "airu_third")
	f.Fuzz(func(t *testing.T, auth, xAPIKey, apiKey string) {
		h := http.Header{}
		if auth != "" {
			h.Set("Authorization", auth)
		}
		if xAPIKey != "" {
			h.Set("x-api-key", xAPIKey)
		}
		if apiKey != "" {
			h.Set("api-key", apiKey)
		}
		_ = extractAPIKey(h)
	})
}
