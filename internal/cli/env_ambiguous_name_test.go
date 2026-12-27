package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// #1174. Names are not unique, and the API lists the newest first, deleted ones included. A name used
// to mean the first match, so `env delete demo --force` could delete the wrong environment in silence.

const (
	newerID, newerShort = "aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa"
	olderID, olderShort = "bbbbbbbb-0000-4000-8000-000000000002", "bbbbbbbb"
)

func namedEnv(id, short, status, version, created, deleted string) string {
	return fmt.Sprintf(`{"id":%q,"shortId":%q,"name":"demo-%s","displayName":"demo","status":%q,"bcVersion":%q,"createdAt":%q,"deletedAt":%s}`,
		id, short, short, status, version, created, deleted)
}

var (
	newerLive    = namedEnv(newerID, newerShort, "running", "29.1.1.0", "2026-12-27T09:30:00Z", "null")
	newerDeleted = namedEnv(newerID, newerShort, "deleted", "29.1.1.0", "2026-12-27T09:30:00Z", `"2026-12-27T10:00:00Z"`)
	olderLive    = namedEnv(olderID, olderShort, "hibernated", "28.5.2.0", "2026-12-20T08:15:00Z", "null")
	olderDeleted = namedEnv(olderID, olderShort, "deleted", "28.5.2.0", "2026-12-20T08:15:00Z", `"2026-12-21T10:00:00Z"`)
)

// nameServer lists envs as given and answers every by-id call; it records all calls but the list.
func nameServer(t *testing.T, envs ...string) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/environments" {
			_, _ = w.Write([]byte("[" + strings.Join(envs, ",") + "]"))
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte(olderLive))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestEnvDelete_ByName_NeverGuesses(t *testing.T) {
	const deletePath = "DELETE /api/v1/environments/"
	cases := []struct {
		name, arg string
		envs      []string
		code      int
		calls     string
	}{
		{"two live", "demo", []string{newerLive, olderLive}, 1, ""},
		{"two live, other case", "DEMO", []string{newerLive, olderLive}, 1, ""},
		{"one live, a newer one deleted", "demo", []string{newerDeleted, olderLive}, 0, deletePath + olderID},
		{"only deleted ones", "demo", []string{newerDeleted, olderDeleted}, 5, ""},
		{"one live", "demo", []string{olderLive}, 0, deletePath + olderID},
		{"two live, by short id", olderShort, []string{newerLive, olderLive}, 0, deletePath + olderShort},
		{"two live, by id", olderID, []string{newerLive, olderLive}, 0, deletePath + olderID},
		{"two live, by the full container name", "demo-" + olderShort, []string{newerLive, olderLive}, 0, deletePath + olderID},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, calls := nameServer(t, c.envs...)
			code, out, _ := runExit(t, "--api-url", srv.URL, "--token", "bdk_test", "env", "delete", c.arg, "--force")
			if code != c.code {
				t.Errorf("exit = %d, want %d; output: %s", code, c.code, out)
			}
			if got := strings.Join(*calls, ","); got != c.calls {
				t.Errorf("requests after the list = %q, want %q", got, c.calls)
			}
		})
	}
}

// Everything a person or an agent needs to repeat the command, on one line, and a code to branch on.
func TestEnvByAmbiguousName_NamesEachMatch(t *testing.T) {
	for _, verb := range [][]string{{"delete", "demo", "--force"}, {"get", "demo"}, {"hibernate", "demo"}, {"resume", "demo"}} {
		srv, calls := nameServer(t, newerLive, olderLive)
		args := append([]string{"--api-url", srv.URL, "--token", "bdk_test", "-o", "json", "env"}, verb...)
		code, out, _ := runExit(t, args...)

		var got jsonError
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("env %s: stderr is not one JSON object: %v\n%s", verb[0], err, out)
		}
		if code != 1 || got.ExitCode != 1 || got.Error != "ambiguous_name" {
			t.Errorf("env %s: exit %d, %+v; want exit 1 and ambiguous_name", verb[0], code, got)
		}
		for _, want := range []string{
			"aaaaaaaa (running, BC 29.1.1.0, created 2026-12-27 09:30 UTC)",
			"bbbbbbbb (hibernated, BC 28.5.2.0, created 2026-12-20 08:15 UTC)",
		} {
			if !strings.Contains(got.Message, want) {
				t.Errorf("env %s: the message lacks %q: %s", verb[0], want, got.Message)
			}
		}
		if strings.Contains(got.Message, "\n") {
			t.Errorf("env %s: the message must stay on one line: %q", verb[0], got.Message)
		}
		if len(*calls) != 0 {
			t.Errorf("env %s: sent %v, want nothing", verb[0], *calls)
		}
	}
}
