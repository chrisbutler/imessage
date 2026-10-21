package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"
)

func TestContactProfileSyncIncludesDirectChatsAndGroups(t *testing.T) {
	direct := &Portal{Portal: &database.Portal{GUID: "any;-;+12025550123", MXID: "!direct:test"}, Identifier: imessage.Identifier{Service: "any", LocalID: "+12025550123"}}
	group := &Portal{Portal: &database.Portal{GUID: "any;+;group", MXID: "!group:test"}, Identifier: imessage.Identifier{Service: "any", LocalID: "group", IsGroup: true}}
	portals := []*Portal{nil, direct, group, direct, {Portal: &database.Portal{GUID: "unbridged"}}}
	if got := contactProfileRooms(portals); !reflect.DeepEqual(got, []id.RoomID{"!direct:test", "!group:test"}) {
		t.Fatalf("profile rooms %v omit direct chats or include unused/duplicate rooms", got)
	}
}

func TestContactDisplayNameReconcilesRemoteDrift(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		failWrite, staleReadback bool
	}{
		{name: "remote phone number despite correct local contact"},
		{name: "failed writes are retried", failWrite: true},
		{name: "accepted writes require matching readback", staleReadback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := "+12025550123"
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/_matrix/client/v3/profile/@ghost:test/displayname" {
					t.Errorf("unexpected profile path %s", r.URL.Path)
				}
				if r.Method == http.MethodPut {
					writes++
					if tc.failWrite {
						w.WriteHeader(403)
						_, _ = w.Write([]byte(`{"errcode":"M_FORBIDDEN","error":"test"}`))
						return
					}
					var body map[string]string
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if !tc.staleReadback {
						remote = body["displayname"]
					}
					_, _ = w.Write([]byte(`{}`))
				} else {
					_ = json.NewEncoder(w).Encode(map[string]string{"displayname": remote})
				}
			}))
			defer server.Close()
			client, err := mautrix.NewClient(server.URL, "@ghost:test", "test")
			if err != nil {
				t.Fatal(err)
			}
			changed, err := reconcileContactDisplayName(client, "@ghost:test", "Contact Name")
			if tc.failWrite || tc.staleReadback {
				if err == nil || changed {
					t.Fatal("remote failure reported as repaired")
				}
				_, _ = reconcileContactDisplayName(client, "@ghost:test", "Contact Name")
				if writes != 2 {
					t.Fatal("failed reconciliation was not retried")
				}
			} else {
				if err != nil || !changed || remote != "Contact Name" {
					t.Fatalf("profile was not repaired: %v", err)
				}
				changed, err = reconcileContactDisplayName(client, "@ghost:test", "Contact Name")
				if err != nil || changed || writes != 1 {
					t.Fatal("reconciliation was not idempotent")
				}
			}
			if _, err := reconcileContactDisplayName(client, "@someone-else:test", "Contact Name"); err == nil {
				t.Fatal("accepted a profile client for the wrong user")
			}
		})
	}
}
