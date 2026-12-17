package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

func TestUpdateInstallChecksThenConfirmsTheRunningVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"restart drops POST", 0, `{"current":"1.2.0","from":"1.1.0"}`},
		{"newer release during install", 0, `{"current":"1.10.0","from":"1.1.0"}`},
		{"already current", 0, `"update_available":false`},
		{"failed check", 1, "could not check for updates"},
		{"failed install", 1, "bad signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			checked, installed := false, false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "POST /api/update/check":
					if tc.name == "failed check" {
						http.Error(w, `{"error":"could not check for updates"}`, http.StatusServiceUnavailable)
						return
					}
					checked = true
				case "GET /api/update":
					switch {
					case !checked || tc.name == "already current":
						io.WriteString(w, `{"current":"1.1.0","latest":"v1.1.0","update_available":false}`)
					case !installed:
						io.WriteString(w, `{"current":"1.1.0","latest":"v1.2.0","update_available":true}`)
					case tc.name == "newer release during install":
						io.WriteString(w, `{"current":"1.10.0"}`)
					default:
						io.WriteString(w, `{"current":"v1.2.0"}`)
					}
				case "POST /api/update":
					if !checked || installed || tc.name == "already current" {
						t.Error("unexpected install")
					}
					installed = true
					if tc.name == "failed install" {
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
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		got, err := waitForUpdate("1.3.0", func() (updateState, error) {
			reads++
			switch reads {
			case 1:
				return updateState{}, errNotRunning
			case 2:
				return updateState{Current: "1.2.0", Latest: "1.3.0"}, nil
			default:
				return updateState{Current: "1.3.0"}, nil
			}
		})
		if err != nil || got != "1.3.0" || reads != 3 {
			t.Fatalf("got %q after %d reads: %v", got, reads, err)
		}
		for _, current := range []string{"", "1.2.0"} {
			_, err := waitForUpdate("1.3.0", func() (updateState, error) {
				if current == "" {
					return updateState{}, errNotRunning
				}
				return updateState{Current: current}, nil
			})
			if err == nil || !strings.Contains(err.Error(), "timed out") {
				t.Fatalf("running %q: %v", current, err)
			}
		}
	})
}
