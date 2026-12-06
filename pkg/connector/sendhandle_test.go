package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// sendHandleFixture adds a wildcard identity, which Fastmail allows on a
// domain without a fixed alias list: any local part sends from it.
func sendHandleFixture(t *testing.T) (*EmailClient, *fakeMail, *fakeOutbox, *bridgev2.Portal) {
	t.Helper()
	c, fm, out, portal := outgoingFixture(t)
	fm.identities = append(fm.identities, jmap.Identity{ID: "I3", Name: "Team", Email: "*@team.example.org"})
	if err := c.refreshAccount(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, fm, out, portal
}

func handleCall(c *EmailClient, portal *bridgev2.Portal, method, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, "/v3/send_handle/"+string(portal.MXID), strings.NewReader(body))
	rec := httptest.NewRecorder()
	c.serveSendHandle(rec, req, portal)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestSendHandleView(t *testing.T) {
	c, _, _, portal := sendHandleFixture(t)
	code, v := handleCall(c, portal, http.MethodGet, "")
	want := map[string]any{
		"send_from":          "mailto:me@example.org",
		"reason":             "default",
		"chosen_by":          nil,
		"addressed":          nil,
		"their_address":      "mailto:bob@example.net",
		"available":          []any{"mailto:me@example.org", "mailto:alias@example.org"},
		"available_patterns": []any{"mailto:*@team.example.org"},
		"changeable":         true,
	}
	if code != 200 || !reflect.DeepEqual(v, want) {
		t.Errorf("%d\n got %v\nwant %v", code, v, want)
	}
}

func TestSendHandleChooseWildcardAddress(t *testing.T) {
	ctx := context.Background()
	c, fm, out, portal := sendHandleFixture(t)
	c.Main.Config.SendDelaySeconds = 0
	code, v := handleCall(c, portal, http.MethodPut, `{"send_from":"mailto:Greg@team.example.org"}`)
	if code != 200 || v["send_from"] != "mailto:greg@team.example.org" || v["reason"] != "chosen" || v["chosen_by"] != "client" {
		t.Fatalf("%d %v", code, v)
	}
	var published []string
	for _, s := range out.stateLog {
		if strings.Contains(s, " net.graysons.fastmail.handles ") {
			published = append(published, s)
		}
	}
	if len(published) != 1 || !strings.Contains(published[0], `"send_from":"mailto:greg@team.example.org"`) {
		t.Errorf("state events %v", out.stateLog)
	}
	if _, err := c.HandleMatrixMessage(ctx, matrixMsg(portal, "hello")); err != nil {
		t.Fatal(err)
	}
	if d := fm.sent[0]; d.From.Email != "greg@team.example.org" || d.IdentityID != "I3" {
		t.Errorf("sent from %v identity %s", d.From, d.IdentityID)
	}
	for _, bad := range []string{`{"send_from":"mailto:*@team.example.org"}`, `{"send_from":"mailto:stranger@example.com"}`, `{"send_from":"tel:+13125550101"}`} {
		if code, v := handleCall(c, portal, http.MethodPut, bad); code != 400 || v["errcode"] != "NET.GRAYSONS.BRIDGE.NOT_YOUR_ADDRESS" {
			t.Errorf("%s: %d %v", bad, code, v)
		}
	}
	if code, v := handleCall(c, portal, http.MethodPut, `nope`); code != 400 || v["errcode"] != "M_BAD_JSON" {
		t.Errorf("%d %v", code, v)
	}
	if code, v := handleCall(c, portal, http.MethodPut, `{"send_from":null}`); code != 200 || v["reason"] != "default" || v["chosen_by"] != nil || v["send_from"] != "mailto:me@example.org" {
		t.Errorf("clear: %d %v", code, v)
	}
	n := len(out.stateLog)
	handleCall(c, portal, http.MethodPut, `{"send_from":null}`)
	if len(out.stateLog) != n {
		t.Errorf("state resent without a change: %v", out.stateLog[n:])
	}
}

// Email groups can send from any identity, unlike iMessage groups.
func TestSendHandleGroupChangeable(t *testing.T) {
	c, _, _, _ := sendHandleFixture(t)
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	// No one address is "theirs" in a group, whatever was recorded.
	group := testPortal(groupPortalID(people), &PortalMetadata{Kind: portalKindGroup, People: people, TheirLast: "bob@example.net"})
	code, v := handleCall(c, group, http.MethodPut, `{"send_from":"mailto:alias@example.org"}`)
	if code != 200 || v["send_from"] != "mailto:alias@example.org" || v["changeable"] != true || v["their_address"] != nil {
		t.Errorf("%d %v", code, v)
	}
}

// Mail the user sends from Fastmail itself, from another identity, moves
// the room's choice there, as an iMessage send from an Apple device does.
func TestSendHandleFollowsFastmailSends(t *testing.T) {
	ctx := context.Background()
	c, _, _, portal := sendHandleFixture(t)
	e := mkEmail("M1", "T1", "alias@example.org", []string{"bob@example.net"}, nil)
	c.observeLive(ctx, portal, e, &route{portalID: portal.ID, kind: portalKindPerson, fromMe: true})
	_, v := handleCall(c, portal, http.MethodGet, "")
	if v["send_from"] != "mailto:alias@example.org" || v["reason"] != "chosen" || v["chosen_by"] != "fastmail" {
		t.Errorf("after a Fastmail send: %v", v)
	}
	// A client choice then wins, and a send from the current address changes nothing.
	handleCall(c, portal, http.MethodPut, `{"send_from":"mailto:me@example.org"}`)
	e2 := mkEmail("M2", "T1", "me@example.org", []string{"bob@example.net"}, nil)
	c.observeLive(ctx, portal, e2, &route{portalID: portal.ID, kind: portalKindPerson, fromMe: true})
	if _, v = handleCall(c, portal, http.MethodGet, ""); v["chosen_by"] != "client" {
		t.Errorf("after a send from the chosen address: %v", v)
	}
}

func TestSendHandleNotConnected(t *testing.T) {
	c, fm, _, portal := sendHandleFixture(t)
	fm.identities = nil
	c.identities = nil
	if code, v := handleCall(c, portal, http.MethodGet, ""); code != 503 || v["errcode"] != "NET.GRAYSONS.BRIDGE.NOT_CONNECTED" {
		t.Errorf("%d %v", code, v)
	}
}
