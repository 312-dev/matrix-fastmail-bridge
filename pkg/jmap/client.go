// matrix-fastmail-bridge - A Matrix-email puppeting bridge for Fastmail.
// Copyright (C) 2026 Grayson Adams
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

// Package jmap is a small JMAP client (RFC 8620, 8621 and 9610) covering what
// the bridge needs from Fastmail: the session, mail queries and changes,
// submission, blobs, contact cards and the EventSource push stream.
package jmap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

const (
	CapCore       = "urn:ietf:params:jmap:core"
	CapMail       = "urn:ietf:params:jmap:mail"
	CapSubmission = "urn:ietf:params:jmap:submission"
	CapContacts   = "urn:ietf:params:jmap:contacts"

	FastmailSessionURL = "https://api.fastmail.com/jmap/session"
)

var (
	ErrUnauthorized           = errors.New("jmap: the token was rejected")
	ErrCannotCalculateChanges = errors.New("jmap: cannotCalculateChanges")
)

// MethodError is a method-level error response ("error" in place of the
// method's result).
type MethodError struct {
	Method      string
	Type        string `json:"type"`
	Description string `json:"description"`
}

func (e *MethodError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("jmap: %s failed: %s (%s)", e.Method, e.Type, e.Description)
	}
	return fmt.Sprintf("jmap: %s failed: %s", e.Method, e.Type)
}

func (e *MethodError) Is(target error) bool {
	return target == ErrCannotCalculateChanges && e.Type == "cannotCalculateChanges"
}

// SetError is a per-object failure from a /set method.
type SetError struct {
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Properties  []string `json:"properties"`
}

func (e *SetError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("jmap: %s: %s", e.Type, e.Description)
	}
	return "jmap: " + e.Type
}

// HTTPError is a non-2xx answer to a request.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("jmap: HTTP %d: %s", e.Status, e.Body)
}

type Session struct {
	Capabilities    map[string]json.RawMessage `json:"capabilities"`
	Accounts        map[string]Account         `json:"accounts"`
	PrimaryAccounts map[string]string          `json:"primaryAccounts"`
	Username        string                     `json:"username"`
	APIURL          string                     `json:"apiUrl"`
	DownloadURL     string                     `json:"downloadUrl"`
	UploadURL       string                     `json:"uploadUrl"`
	EventSourceURL  string                     `json:"eventSourceUrl"`
	State           string                     `json:"state"`
}

type Account struct {
	Name       string `json:"name"`
	IsPersonal bool   `json:"isPersonal"`
}

func (s *Session) HasCapability(capability string) bool {
	_, ok := s.Capabilities[capability]
	return ok
}

// AccountID is the primary account for a capability, falling back to the
// mail account.
func (s *Session) AccountID(capability string) string {
	if id := s.PrimaryAccounts[capability]; id != "" {
		return id
	}
	return s.PrimaryAccounts[CapMail]
}

type Client struct {
	HTTP       *http.Client
	SessionURL string
	token      string

	lock    sync.Mutex
	session *Session
}

func NewClient(httpClient *http.Client, sessionURL, token string) *Client {
	if sessionURL == "" {
		sessionURL = FastmailSessionURL
	}
	return &Client{HTTP: httpClient, SessionURL: sessionURL, token: token}
}

func (c *Client) authorize(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.token)
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	c.authorize(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		resp.Body.Close()
		c.lock.Lock()
		c.session = nil
		c.lock.Unlock()
		return nil, ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(b)}
	}
	return resp, nil
}

// Session fetches the session resource once and caches it. Refresh drops the
// cache.
func (c *Client) Session(ctx context.Context) (*Session, error) {
	c.lock.Lock()
	cached := c.session
	c.lock.Unlock()
	if cached != nil {
		return cached, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.SessionURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var s Session
	if err = json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return nil, fmt.Errorf("jmap: decoding session: %w", err)
	}
	if s.APIURL == "" || s.AccountID(CapMail) == "" {
		return nil, errors.New("jmap: session has no API URL or mail account")
	}
	c.lock.Lock()
	c.session = &s
	c.lock.Unlock()
	return &s, nil
}

func (c *Client) Refresh() {
	c.lock.Lock()
	c.session = nil
	c.lock.Unlock()
}

// Invocation is one method call. Args are marshalled as given.
type Invocation struct {
	Name   string
	Args   any
	CallID string
}

func (i Invocation) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{i.Name, i.Args, i.CallID})
}

// Response is one method response; Args is left raw for the caller.
type Response struct {
	Name   string
	Args   json.RawMessage
	CallID string
}

func (r *Response) UnmarshalJSON(b []byte) error {
	var arr []json.RawMessage
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	if len(arr) != 3 {
		return errors.New("jmap: method response is not a triple")
	}
	if err := json.Unmarshal(arr[0], &r.Name); err != nil {
		return err
	}
	r.Args = arr[1]
	return json.Unmarshal(arr[2], &r.CallID)
}

// Call sends one request and returns the responses in order.
func (c *Client) Call(ctx context.Context, using []string, calls ...Invocation) ([]Response, error) {
	s, err := c.Session(ctx)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"using": using, "methodCalls": calls})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.APIURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		MethodResponses []Response `json:"methodResponses"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("jmap: decoding response: %w", err)
	}
	return out.MethodResponses, nil
}

// result finds the response for callID and decodes it into into, turning an
// "error" response into a *MethodError.
func result(resps []Response, method, callID string, into any) error {
	for _, r := range resps {
		if r.CallID != callID {
			continue
		}
		if r.Name == "error" {
			me := &MethodError{Method: method}
			_ = json.Unmarshal(r.Args, me)
			return me
		}
		if r.Name != method {
			continue
		}
		if into == nil {
			return nil
		}
		return json.Unmarshal(r.Args, into)
	}
	return fmt.Errorf("jmap: no %s response for call %s", method, callID)
}

// call is Call for a single method with the account id filled in.
func (c *Client) call(ctx context.Context, capability string, using []string, method string, args map[string]any, into any) error {
	s, err := c.Session(ctx)
	if err != nil {
		return err
	}
	args["accountId"] = s.AccountID(capability)
	resps, err := c.Call(ctx, using, Invocation{Name: method, Args: args, CallID: "0"})
	if err != nil {
		return err
	}
	return result(resps, method, "0", into)
}

func expandTemplate(tmpl string, vars map[string]string) string {
	out := tmpl
	for k, v := range vars {
		out = strings.ReplaceAll(out, "{"+k+"}", url.PathEscape(v))
	}
	return out
}

// Upload stores data as a blob and returns its id.
func (c *Client) Upload(ctx context.Context, data []byte, contentType string) (string, error) {
	s, err := c.Session(ctx)
	if err != nil {
		return "", err
	}
	u := expandTemplate(s.UploadURL, map[string]string{"accountId": s.AccountID(CapMail)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		BlobID string `json:"blobId"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.BlobID == "" {
		return "", errors.New("jmap: upload returned no blob id")
	}
	return out.BlobID, nil
}

// Download fetches a blob. name only shapes the URL; Fastmail ignores it.
func (c *Client) Download(ctx context.Context, blobID, contentType, name string) ([]byte, error) {
	s, err := c.Session(ctx)
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = "file"
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	u := strings.NewReplacer(
		"{accountId}", url.PathEscape(s.AccountID(CapMail)),
		"{blobId}", url.PathEscape(blobID),
		"{name}", url.PathEscape(name),
		"{type}", url.QueryEscape(contentType),
	).Replace(s.DownloadURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}
