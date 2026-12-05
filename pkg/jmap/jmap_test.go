package jmap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer answers the session request and hands every API request to
// handle, which gets the decoded method calls and returns the responses.
type fakeServer struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	handle  func(calls []rawInvocation) []any
	reqs    [][]rawInvocation
	using   [][]string
	uploads [][]byte
	sse     func(w http.ResponseWriter, r *http.Request)
}

type rawInvocation struct {
	Name   string
	Args   map[string]any
	CallID string
}

func (r *rawInvocation) UnmarshalJSON(b []byte) error {
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	if len(arr) != 3 {
		return errors.New("invocation is not a triple")
	}
	if err := json.Unmarshal(arr[0], &r.Name); err != nil {
		return err
	}
	if err := json.Unmarshal(arr[1], &r.Args); err != nil {
		return err
	}
	return json.Unmarshal(arr[2], &r.CallID)
}

func newFakeServer(t *testing.T) *fakeServer {
	fs := &fakeServer{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /jmap/session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		base := "http://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"capabilities": map[string]any{
				CapCore: map[string]any{"maxSizeUpload": 50000000, "maxObjectsInGet": 500},
				CapMail: map[string]any{}, CapSubmission: map[string]any{}, CapContacts: map[string]any{},
			},
			"accounts": map[string]any{
				"u1": map[string]any{"name": "me@example.org", "isPersonal": true},
			},
			"primaryAccounts": map[string]any{CapMail: "u1", CapSubmission: "u1", CapContacts: "u1"},
			"username":        "me@example.org",
			"apiUrl":          base + "/jmap/api/",
			"downloadUrl":     base + "/jmap/download/{accountId}/{blobId}/{name}?type={type}",
			"uploadUrl":       base + "/jmap/upload/{accountId}/",
			"eventSourceUrl":  base + "/jmap/event/?types={types}&closeafter={closeafter}&ping={ping}",
			"state":           "s1",
		})
	})
	mux.HandleFunc("POST /jmap/api/", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Using       []string        `json:"using"`
			MethodCalls []rawInvocation `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
			w.WriteHeader(400)
			return
		}
		fs.mu.Lock()
		fs.reqs = append(fs.reqs, req.MethodCalls)
		fs.using = append(fs.using, req.Using)
		fs.mu.Unlock()
		resps := fs.handle(req.MethodCalls)
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": resps, "sessionState": "s1"})
	})
	mux.HandleFunc("POST /jmap/upload/u1/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fs.mu.Lock()
		fs.uploads = append(fs.uploads, b)
		fs.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"accountId": "u1", "blobId": "B-up", "type": r.Header.Get("Content-Type"), "size": len(b)})
	})
	mux.HandleFunc("GET /jmap/download/u1/{blob}/{name}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("blob:" + r.PathValue("blob") + ":" + r.PathValue("name") + ":" + r.URL.Query().Get("type")))
	})
	mux.HandleFunc("GET /jmap/event/", func(w http.ResponseWriter, r *http.Request) {
		fs.sse(w, r)
	})
	fs.srv = httptest.NewServer(mux)
	t.Cleanup(fs.srv.Close)
	return fs
}

func (fs *fakeServer) client() *Client {
	return NewClient(fs.srv.Client(), fs.srv.URL+"/jmap/session", "tok")
}

func resp(name string, args any, callID string) []any { return []any{name, args, callID} }

func TestSessionPicksMailAccount(t *testing.T) {
	fs := newFakeServer(t)
	c := fs.client()
	s, err := c.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.AccountID(CapMail) != "u1" || s.Username != "me@example.org" {
		t.Errorf("got account %q user %q", s.AccountID(CapMail), s.Username)
	}
	if !s.HasCapability(CapContacts) || s.HasCapability("urn:example:nope") {
		t.Error("capability check wrong")
	}
}

func TestSessionBadToken(t *testing.T) {
	fs := newFakeServer(t)
	c := NewClient(fs.srv.Client(), fs.srv.URL+"/jmap/session", "wrong")
	_, err := c.Session(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("want ErrUnauthorized, got %v", err)
	}
}

func TestMethodErrorSurfaces(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{resp("error", map[string]any{"type": "cannotCalculateChanges"}, calls[0].CallID)}
	}
	_, err := fs.client().EmailChanges(context.Background(), "old", 100)
	if !errors.Is(err, ErrCannotCalculateChanges) {
		t.Errorf("want ErrCannotCalculateChanges, got %v", err)
	}
	var me *MethodError
	if !errors.As(err, &me) || me.Type != "cannotCalculateChanges" {
		t.Errorf("want MethodError, got %#v", err)
	}
}

func TestQueryEmailsShape(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{resp("Email/query", map[string]any{"ids": []string{"M1", "M2"}, "position": 3, "total": 10, "queryState": "q"}, calls[0].CallID)}
	}
	res, err := fs.client().QueryEmails(context.Background(), EmailQuery{
		Filter: FilterOperator{Operator: "OR", Conditions: []any{EmailFilter{From: "a@example.com"}, EmailFilter{To: "a@example.com"}}},
		Sort:   []Comparator{{Property: "receivedAt", IsAscending: false}},
		Anchor: "M0", AnchorOffset: 1, Limit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.IDs) != 2 || res.Total != 10 || res.Position != 3 {
		t.Errorf("result %+v", res)
	}
	args := fs.reqs[0][0].Args
	if args["accountId"] != "u1" || args["anchor"] != "M0" || args["anchorOffset"].(float64) != 1 || args["limit"].(float64) != 2 {
		t.Errorf("args %v", args)
	}
	f := args["filter"].(map[string]any)
	if f["operator"] != "OR" || len(f["conditions"].([]any)) != 2 {
		t.Errorf("filter %v", f)
	}
	if _, ok := args["position"]; ok {
		t.Error("position sent alongside anchor")
	}
}

func TestGetEmailsParsesHeadersAndBodies(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{resp("Email/get", map[string]any{"state": "e5", "list": []any{map[string]any{
			"id": "M1", "threadId": "T1", "mailboxIds": map[string]bool{"inbox": true},
			"keywords": map[string]bool{"$seen": true}, "receivedAt": "2026-12-01T10:00:00Z",
			"messageId": []string{"abc@example.com"}, "inReplyTo": nil, "references": nil,
			"from":    []any{map[string]any{"name": "Alice", "email": "Alice@Example.com"}},
			"to":      []any{map[string]any{"email": "me@example.org"}},
			"subject": "Hello", "header:Auto-Submitted:asText": "auto-replied", "header:List-Id:asText": nil,
			"htmlBody":   []any{map[string]any{"partId": "1", "type": "text/html"}},
			"bodyValues": map[string]any{"1": map[string]any{"value": "<p>hi</p>"}},
			"attachments": []any{map[string]any{"partId": "2", "blobId": "B2", "type": "image/png", "name": "a.png", "size": 1234,
				"disposition": "inline", "cid": "img1"}},
		}}, "notFound": []string{"M9"}}, calls[0].CallID)}
	}
	emails, notFound, state, err := fs.client().GetEmails(context.Background(), []string{"M1", "M9"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if state != "e5" || len(notFound) != 1 || len(emails) != 1 {
		t.Fatalf("state %q notFound %v emails %d", state, notFound, len(emails))
	}
	e := emails[0]
	if e.AutoSubmitted != "auto-replied" || e.From[0].Email != "Alice@Example.com" || !e.Keywords["$seen"] {
		t.Errorf("email %+v", e)
	}
	if !e.ReceivedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("receivedAt %v", e.ReceivedAt)
	}
	if e.BodyValues["1"].Value != "<p>hi</p>" || e.Attachments[0].Cid != "img1" || e.Attachments[0].Size != 1234 {
		t.Errorf("parts %+v", e)
	}
	args := fs.reqs[0][0].Args
	if args["fetchHTMLBodyValues"] != true || args["fetchTextBodyValues"] != true {
		t.Errorf("body values not requested: %v", args)
	}
	props := args["properties"].([]any)
	found := false
	for _, p := range props {
		if p == "header:List-Id:asText" {
			found = true
		}
	}
	if !found {
		t.Errorf("default properties lack List-Id: %v", props)
	}
}

func TestEmailChanges(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{resp("Email/changes", map[string]any{"oldState": "a", "newState": "b", "hasMoreChanges": true,
			"created": []string{"M1"}, "updated": []string{"M2"}, "destroyed": []string{"M3"}}, calls[0].CallID)}
	}
	ch, err := fs.client().EmailChanges(context.Background(), "a", 50)
	if err != nil {
		t.Fatal(err)
	}
	if ch.NewState != "b" || !ch.HasMoreChanges || ch.Created[0] != "M1" || ch.Updated[0] != "M2" || ch.Destroyed[0] != "M3" {
		t.Errorf("changes %+v", ch)
	}
	if fs.reqs[0][0].Args["sinceState"] != "a" || fs.reqs[0][0].Args["maxChanges"].(float64) != 50 {
		t.Errorf("args %v", fs.reqs[0][0].Args)
	}
}

func TestSendEmailRequestShape(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{
			resp("Email/set", map[string]any{"created": map[string]any{"draft": map[string]any{"id": "M-new", "threadId": "T1"}}}, calls[0].CallID),
			resp("EmailSubmission/set", map[string]any{"created": map[string]any{"send": map[string]any{"id": "S1"}}}, calls[1].CallID),
			resp("Email/set", map[string]any{"updated": map[string]any{"M-new": nil}}, "implicit"),
		}
	}
	res, err := fs.client().SendEmail(context.Background(), &Draft{
		IdentityID: "I1",
		From:       EmailAddress{Name: "Me", Email: "me@example.org"},
		To:         []EmailAddress{{Email: "alice@example.com"}},
		CC:         []EmailAddress{{Email: "bob@example.com"}},
		Subject:    "Re: Hello",
		MessageID:  "new@example.org",
		InReplyTo:  []string{"abc@example.com"},
		References: []string{"root@example.com", "abc@example.com"},
		TextBody:   "hi",
		HTMLBody:   "<p>hi</p>",
		Attachments: []DraftAttachment{
			{BlobID: "B-up", Type: "image/png", Name: "a.png"},
		},
		DraftsMailboxID: "drafts", SentMailboxID: "sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.EmailID != "M-new" || res.ThreadID != "T1" {
		t.Errorf("result %+v", res)
	}
	calls := fs.reqs[0]
	if calls[0].Name != "Email/set" || calls[1].Name != "EmailSubmission/set" {
		t.Fatalf("calls %v %v", calls[0].Name, calls[1].Name)
	}
	draft := calls[0].Args["create"].(map[string]any)["draft"].(map[string]any)
	if draft["subject"] != "Re: Hello" || draft["mailboxIds"].(map[string]any)["drafts"] != true || draft["keywords"].(map[string]any)["$draft"] != true {
		t.Errorf("draft %v", draft)
	}
	if draft["messageId"].([]any)[0] != "new@example.org" || draft["inReplyTo"].([]any)[0] != "abc@example.com" || len(draft["references"].([]any)) != 2 {
		t.Errorf("threading headers %v", draft)
	}
	if draft["cc"].([]any)[0].(map[string]any)["email"] != "bob@example.com" {
		t.Errorf("cc %v", draft["cc"])
	}
	// multipart/mixed with an alternative body and the attachment
	bs := draft["bodyStructure"].(map[string]any)
	if bs["type"] != "multipart/mixed" || len(bs["subParts"].([]any)) != 2 {
		t.Errorf("bodyStructure %v", bs)
	}
	sub := calls[1].Args["create"].(map[string]any)["send"].(map[string]any)
	if sub["emailId"] != "#draft" || sub["identityId"] != "I1" {
		t.Errorf("submission %v", sub)
	}
	rcpt := sub["envelope"].(map[string]any)["rcptTo"].([]any)
	if len(rcpt) != 2 {
		t.Errorf("envelope must include To and CC: %v", rcpt)
	}
	upd := calls[1].Args["onSuccessUpdateEmail"].(map[string]any)["#send"].(map[string]any)
	if upd["mailboxIds/drafts"] != nil || upd["mailboxIds/sent"] != true || upd["keywords/$draft"] != nil || upd["keywords/$seen"] != true {
		t.Errorf("onSuccessUpdateEmail %v", upd)
	}
	if _, has := upd["mailboxIds/drafts"]; !has {
		t.Error("draft mailbox not removed on success")
	}
	using := strings.Join(fs.using[0], " ")
	if !strings.Contains(using, CapSubmission) || !strings.Contains(using, CapMail) {
		t.Errorf("using %v", using)
	}
}

func TestSendEmailNotCreated(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{
			resp("Email/set", map[string]any{"notCreated": map[string]any{"draft": map[string]any{"type": "invalidProperties", "description": "bad"}}}, calls[0].CallID),
			resp("error", map[string]any{"type": "invalidResultReference"}, calls[1].CallID),
		}
	}
	_, err := fs.client().SendEmail(context.Background(), &Draft{IdentityID: "I1", From: EmailAddress{Email: "me@example.org"}, To: []EmailAddress{{Email: "a@example.com"}}, TextBody: "x", DraftsMailboxID: "d", SentMailboxID: "s"})
	var se *SetError
	if !errors.As(err, &se) || se.Type != "invalidProperties" {
		t.Errorf("want SetError, got %v", err)
	}
}

func TestUpdateEmails(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		return []any{resp("Email/set", map[string]any{"updated": map[string]any{"M1": nil}, "notUpdated": map[string]any{"M2": map[string]any{"type": "notFound"}}}, calls[0].CallID)}
	}
	notUpdated, err := fs.client().UpdateEmails(context.Background(), map[string]PatchObject{
		"M1": {"keywords/$seen": true},
		"M2": {"keywords/$flagged": nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	if notUpdated["M2"].Type != "notFound" {
		t.Errorf("notUpdated %v", notUpdated)
	}
	upd := fs.reqs[0][0].Args["update"].(map[string]any)
	if upd["M1"].(map[string]any)["keywords/$seen"] != true {
		t.Errorf("update %v", upd)
	}
	if v, ok := upd["M2"].(map[string]any)["keywords/$flagged"]; !ok || v != nil {
		t.Errorf("null patch must be sent as null: %v", upd["M2"])
	}
}

func TestUploadDownload(t *testing.T) {
	fs := newFakeServer(t)
	c := fs.client()
	blob, err := c.Upload(context.Background(), []byte("data"), "image/png")
	if err != nil || blob != "B-up" || string(fs.uploads[0]) != "data" {
		t.Fatalf("upload %q %v", blob, err)
	}
	b, err := c.Download(context.Background(), "B2", "text/html", "orig name.html")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "blob:B2:orig name.html:text/html" {
		t.Errorf("download %q", b)
	}
}

func TestContactCards(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle = func(calls []rawInvocation) []any {
		switch calls[0].Name {
		case "ContactCard/get":
			return []any{resp("ContactCard/get", map[string]any{"state": "c1", "list": []any{map[string]any{
				"id": "C1", "addressBookIds": map[string]bool{"ab": true},
				"name":   map[string]any{"full": "Alice Example"},
				"emails": map[string]any{"e2": map[string]any{"address": "alice@work.example.com", "pref": 2}, "e1": map[string]any{"address": "alice@example.com", "pref": 1}},
				"phones": map[string]any{"p1": map[string]any{"number": "+1 555 0100"}},
				"media":  map[string]any{"m1": map[string]any{"kind": "photo", "uri": "data:image/png;base64,AAAA"}},
			}}}, calls[0].CallID)}
		case "ContactCard/set":
			return []any{resp("ContactCard/set", map[string]any{"created": map[string]any{"new": map[string]any{"id": "C2"}}, "updated": map[string]any{"C1": nil}}, calls[0].CallID)}
		case "ContactCard/changes":
			return []any{resp("ContactCard/changes", map[string]any{"oldState": "c1", "newState": "c2", "created": []string{}, "updated": []string{"C1"}, "destroyed": []string{"C3"}}, calls[0].CallID)}
		case "AddressBook/get":
			return []any{resp("AddressBook/get", map[string]any{"list": []any{map[string]any{"id": "ab0", "name": "Shared"}, map[string]any{"id": "ab", "name": "Personal", "isDefault": true}}}, calls[0].CallID)}
		}
		t.Errorf("unexpected %s", calls[0].Name)
		return nil
	}
	c := fs.client()
	cards, state, err := c.GetCards(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if state != "c1" || len(cards) != 1 {
		t.Fatalf("cards %v state %q", cards, state)
	}
	card := cards[0]
	if got := card.EmailAddresses(); len(got) != 2 || got[0] != "alice@example.com" {
		t.Errorf("emails in pref order: %v", got)
	}
	if card.FullName() != "Alice Example" || card.PhoneNumbers()[0] != "+1 555 0100" || card.PhotoURI() == "" {
		t.Errorf("card %+v", card)
	}
	if fs.reqs[0][0].Args["ids"] != nil {
		t.Error("nil ids must fetch all cards")
	}
	if !strings.Contains(strings.Join(fs.using[0], " "), CapContacts) {
		t.Errorf("using %v", fs.using[0])
	}

	ch, err := c.CardChanges(context.Background(), "c1")
	if err != nil || ch.NewState != "c2" || ch.Destroyed[0] != "C3" {
		t.Errorf("changes %+v %v", ch, err)
	}
	ab, err := c.DefaultAddressBook(context.Background())
	if err != nil || ab != "ab" {
		t.Errorf("default address book %q %v", ab, err)
	}
	id, err := c.CreateCard(context.Background(), "ab", "Bob", []string{"bob@example.com", "bob@example.org"})
	if err != nil || id != "C2" {
		t.Errorf("create %q %v", id, err)
	}
	last := fs.reqs[len(fs.reqs)-1][0].Args["create"].(map[string]any)["new"].(map[string]any)
	if last["@type"] != "Card" || len(last["emails"].(map[string]any)) != 2 || last["addressBookIds"].(map[string]any)["ab"] != true {
		t.Errorf("created card %v", last)
	}
	if err = c.UpdateCard(context.Background(), "C1", PatchObject{"emails/b1": map[string]any{"@type": "EmailAddress", "address": "x@example.com"}}); err != nil {
		t.Error(err)
	}
}

func TestEventSource(t *testing.T) {
	fs := newFakeServer(t)
	fs.sse = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("types") != "Email,ContactCard" || r.URL.Query().Get("closeafter") != "no" {
			t.Errorf("query %v", r.URL.RawQuery)
		}
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("accept %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, ": comment\n\nevent: ping\ndata: {\"interval\":60}\n\n")
		_, _ = io.WriteString(w, "event: state\ndata: {\"@type\":\"StateChange\",\n")
		_, _ = io.WriteString(w, "data: \"changed\":{\"u1\":{\"Email\":\"e9\"}}}\nid: 1\n\n")
		fl.Flush()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []StateChange
	err := fs.client().RunEventSource(ctx, []string{"Email", "ContactCard"}, 60, func(sc StateChange) {
		got = append(got, sc)
	}, nil)
	if !errors.Is(err, io.EOF) {
		t.Errorf("want EOF when the stream ends, got %v", err)
	}
	if len(got) != 1 || got[0].Changed["u1"]["Email"] != "e9" {
		t.Errorf("state changes %+v", got)
	}
}
