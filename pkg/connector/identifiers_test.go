package connector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
)

func alicePortal(t *testing.T, c *EmailClient, fm *fakeMail) *bridgev2.Portal {
	t.Helper()
	fm.addCard(aliceCard())
	if err := c.loadCards(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := startChat(t, c, "alice@example.com")
	portal := testPortal(id, &PortalMetadata{Kind: portalKindPerson, CardID: "C1", TheirLast: "alice@work.example.org"})
	portal.MXID = "!alice:example.org"
	return portal
}

func call(c *EmailClient, portal *bridgev2.Portal, method, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, "/v3/identifiers/!alice:example.org", strings.NewReader(body))
	rec := httptest.NewRecorder()
	c.serveIdentifiers(rec, req, portal)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// Ruling 17: the contract's content.
func TestIdentifiersView(t *testing.T) {
	c, fm, _, _ := outgoingFixture(t)
	portal := alicePortal(t, c, fm)
	code, v := call(c, portal, http.MethodGet, "")
	if code != 200 || v["version"].(float64) != 1 || v["network"] != "fastmail" || v["send_from"] != "mailto:me@example.org" || v["reason"] != "default" || v["changeable"] != true {
		t.Fatalf("%d %v", code, v)
	}
	theirs := v["theirs"].([]any)
	if len(theirs) != 2 {
		t.Fatalf("theirs %v", theirs)
	}
	for _, x := range theirs {
		m := x.(map[string]any)
		if m["source"] != "card" || (m["uri"] == "mailto:alice@work.example.org") != (m["last_wrote_from"] == true) {
			t.Errorf("entry %v", m)
		}
	}
	if av := v["available"].([]any); len(av) != 2 || av[1] != "mailto:alias@example.org" {
		t.Errorf("available %v", av)
	}
}

func TestIdentifiersSetSendFrom(t *testing.T) {
	c, fm, out, _ := outgoingFixture(t)
	portal := alicePortal(t, c, fm)
	if code, v := call(c, portal, http.MethodPut, `{"send_from":"mailto:alias@example.org"}`); code != 200 || v["send_from"] != "mailto:alias@example.org" || v["reason"] != "chosen" {
		t.Errorf("%d %v", code, v)
	}
	idStates := func() []string {
		var got []string
		for _, s := range out.stateLog {
			if strings.Contains(s, " net.graysons.bridge.identifiers ") {
				got = append(got, s)
			}
		}
		return got
	}
	if got := idStates(); len(got) != 1 || !strings.Contains(got[0], `"reason":"chosen"`) {
		t.Errorf("state events %v", got)
	}
	if code, v := call(c, portal, http.MethodPut, `{"send_from":"mailto:stranger@example.com"}`); code != 400 || v["errcode"] != "NET.GRAYSONS.BRIDGE.NOT_YOUR_ADDRESS" {
		t.Errorf("%d %v", code, v)
	}
	if code, v := call(c, portal, http.MethodPut, `nope`); code != 400 || v["errcode"] != "M_BAD_JSON" {
		t.Errorf("%d %v", code, v)
	}
	if code, v := call(c, portal, http.MethodPut, `{"send_from":null}`); code != 200 || v["reason"] != "default" {
		t.Errorf("%d %v", code, v)
	}
	// Unchanged content is not sent again.
	n := len(out.stateLog)
	call(c, portal, http.MethodPut, `{"send_from":null}`)
	if len(out.stateLog) != n {
		t.Error("state event resent without a change")
	}
}

func TestIdentifiersAddRemove(t *testing.T) {
	c, fm, _, _ := outgoingFixture(t)
	portal := alicePortal(t, c, fm)
	if code, v := call(c, portal, http.MethodPost, `{"uri":"mailto:alice@home.example.net"}`); code != 200 || len(v["theirs"].([]any)) != 3 {
		t.Errorf("add %d %v", code, v)
	}
	if len(fm.cardUpdates) != 1 {
		t.Errorf("card not updated: %v", fm.cardUpdates)
	}
	cases := []struct {
		method, body, code string
	}{
		{http.MethodPost, `{"uri":"mailto:alice@home.example.net"}`, "NET.GRAYSONS.BRIDGE.ALREADY_PRESENT"},
		{http.MethodPost, `{"uri":"mailto:me@example.org"}`, "NET.GRAYSONS.BRIDGE.OWN_ADDRESS"},
		{http.MethodPost, `{"uri":"tel:+15550100001"}`, "NET.GRAYSONS.BRIDGE.BAD_IDENTIFIER"},
		{http.MethodDelete, `{"uri":"mailto:nobody@example.net"}`, "NET.GRAYSONS.BRIDGE.NOT_IN_CHAT"},
	}
	for _, tc := range cases {
		if _, v := call(c, portal, tc.method, tc.body); v["errcode"] != tc.code {
			t.Errorf("%s %s: %v", tc.method, tc.body, v)
		}
	}
	call(c, portal, http.MethodDelete, `{"uri":"mailto:alice@home.example.net"}`)
	call(c, portal, http.MethodDelete, `{"uri":"mailto:alice@work.example.org"}`)
	if _, v := call(c, portal, http.MethodDelete, `{"uri":"mailto:alice@example.com"}`); v["errcode"] != "NET.GRAYSONS.BRIDGE.LAST_IDENTIFIER" {
		t.Errorf("last: %v", v)
	}
}

func TestIdentifiersGroupNotChangeable(t *testing.T) {
	c, _, _, _ := outgoingFixture(t)
	people := []string{personKey("", "bob@example.net"), personKey("", "carol@example.net")}
	portal := testPortal(groupPortalID(people), &PortalMetadata{Kind: portalKindGroup, People: people})
	code, v := call(c, portal, http.MethodGet, "")
	if code != 200 || v["changeable"] != false || len(v["theirs"].([]any)) != 2 {
		t.Errorf("%d %v", code, v)
	}
	if code, v := call(c, portal, http.MethodPut, `{"send_from":null}`); code != 409 || v["errcode"] != "NET.GRAYSONS.BRIDGE.NOT_CHANGEABLE" {
		t.Errorf("%d %v", code, v)
	}
}
