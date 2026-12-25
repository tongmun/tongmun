package bootstrap

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestFirstAdmin(t *testing.T) {
	const admin = "admin@example.test"
	for _, tc := range []struct {
		name, tongmun, trman string
		deny, race           bool
		want                 error
		writes               int
	}{
		{"both absent", "", "", false, false, nil, 2},
		{"match", admin, admin, false, false, nil, 0},
		{"partial", admin, "", false, false, nil, 1},
		{"conflict", "", "other@example.test", false, false, errConflict, 0},
		{"access denied", "", "", true, false, errAccess, 0},
		{"concurrent mismatch", "", "", false, true, errConflict, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			data := map[string]string{"tongmun": tc.tongmun, "trman": tc.trman}
			writes := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				fields := strings.Split(r.URL.Path, "/")
				ns := fields[4]
				email, ok := data[ns]
				path := "/api/v1/namespaces/" + ns + "/secrets"
				if !ok || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Error("unexpected request")
					w.WriteHeader(403)
					return
				}
				if tc.deny {
					w.WriteHeader(403)
					return
				}
				name := ns + "-admins"
				switch r.Method {
				case "GET":
					if r.URL.Path != path+"/"+name {
						t.Error("wrong read path")
					}
					if email == "" {
						w.WriteHeader(404)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]string{"name": name, "namespace": ns}, "type": "Opaque", "data": map[string][]byte{"emails": []byte(email)}})
				case "POST":
					if tc.race {
						data[ns] = "other@example.test"
						w.WriteHeader(409)
						return
					}
					var item record
					if email != "" || r.URL.Path != path || json.NewDecoder(r.Body).Decode(&item) != nil || item.Metadata.Name != name || item.Metadata.Namespace != ns || item.Type != "Opaque" || len(item.Data) != 1 || string(item.Data["emails"]) != admin {
						t.Error("wrong creation")
						w.WriteHeader(403)
						return
					}
					data[ns] = admin
					writes++
					w.WriteHeader(201)
				default:
					t.Error("mutation")
					w.WriteHeader(405)
				}
			}))
			defer server.Close()
			client := api{client: server.Client(), origin: server.URL, token: "synthetic"}
			for range 2 {
				if err := client.register(t.Context(), admin); !errors.Is(err, tc.want) {
					t.Fatalf("unexpected result %v", err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if writes != tc.writes {
				t.Fatalf("writes %d", writes)
			}
		})
	}
}

func TestSingleAddress(t *testing.T) {
	for _, bad := range []string{"", "first@example.test,second@example.test", "A <a@example.test>", "a\n@b.test", " user@test.invalid", "not-an-email"} {
		if valid(bad) {
			t.Error("accepted invalid address")
		}
	}
	t.Setenv("TONGMUN_INIT_ADMIN", "first@example.test")
	t.Setenv("TONGMUN_OIDC_ALLOWED_EMAILS", "old@example.test")
	if Register(nil, nil) != errConflict {
		t.Error("legacy conflict")
	}
}
