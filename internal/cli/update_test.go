package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

// The server runs 1.1.0 and its cached check says that is the newest.
func TestUpdateInstallChecksThenConfirmsTheRunningVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		latest string // what a fresh check finds; empty if it fails
		after  string // the version running after the install; empty if it fails
		code   int
		want   string
	}{
		{name: "restart drops POST", latest: "1.2.0", after: "v1.2.0", want: `{"current":"1.2.0","from":"1.1.0"}`},
		{name: "newer release during install", latest: "1.2.0", after: "1.10.0", want: `{"current":"1.10.0","from":"1.1.0"}`},
		{name: "already current", latest: "1.1.0", want: `"update_available":false`},
		{name: "failed check", code: 1, want: "could not check for updates"},
		{name: "failed install", latest: "1.2.0", code: 1, want: "bad signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			current, latest := "1.1.0", "1.1.0"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "POST /api/update/check":
					if tc.latest == "" {
						http.Error(w, `{"error":"could not check for updates"}`, http.StatusServiceUnavailable)
						return
					}
					latest = tc.latest
				case "GET /api/update":
					fmt.Fprintf(w, `{"current":%q,"latest":"v%s","update_available":%t}`, current, latest, current != latest)
				case "POST /api/update":
					if current != "1.1.0" || latest == "1.1.0" {
						t.Error("unexpected install")
					}
					current = tc.after
					if tc.after == "" {
						http.Error(w, `{"error":"bad signature"}`, http.StatusInternalServerError)
						return
					}
					panic(http.ErrAbortHandler)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			code, out, stderr := run(t, srv.URL, "", "update", "install", "--yes", "--json")
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, stderr)
			}
		})
	}
}

func TestUpdateWaitsForTheExpectedVersion(t *testing.T) {
	type answer struct {
		st  updateState
		err error
	}
	refused := answer{err: errNotRunning}
	for _, tc := range []struct {
		name    string
		answers []answer // the last one repeats
		want    string
		wantErr string
	}{
		{"restarts into it", []answer{refused, {st: updateState{Current: "1.2.0", Latest: "1.3.0"}}, {st: updateState{Current: "1.3.0"}}}, "1.3.0", ""},
		{"never comes back", []answer{refused}, "", "timed out"},
		{"stays on the old version", []answer{{st: updateState{Current: "1.2.0"}}}, "", "timed out"},
		{"answers with an error", []answer{refused, {err: errors.New("bad signature")}}, "", "bad signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reads := 0
				got, err := waitForUpdate("1.3.0", func() (updateState, error) {
					a := tc.answers[min(reads, len(tc.answers)-1)]
					reads++
					return a.st, a.err
				})
				if tc.wantErr == "" && (err != nil || got != tc.want || reads != len(tc.answers)) {
					t.Fatalf("got %q after %d reads: %v", got, reads, err)
				}
				if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
					t.Fatalf("got %q: %v, want an error saying %q", got, err, tc.wantErr)
				}
			})
		})
	}
}
