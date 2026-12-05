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

package jmap

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// StateChange is the push payload (RFC 8620 section 7.1): for each account,
// the data types whose state moved and their new state strings.
type StateChange struct {
	Type    string                       `json:"@type"`
	Changed map[string]map[string]string `json:"changed"`
}

// RunEventSource holds one EventSource connection (RFC 8620 section 7.3) open
// and calls onChange for every "state" event. It returns when the stream
// ends (io.EOF), fails, or ctx is cancelled; the caller reconnects and runs
// /changes from its saved states so nothing is missed. onConnect, if set, is
// called once the server has accepted the request.
func (c *Client) RunEventSource(ctx context.Context, types []string, pingSeconds int, onChange func(StateChange), onConnect func()) error {
	s, err := c.Session(ctx)
	if err != nil {
		return err
	}
	if s.EventSourceURL == "" {
		return errors.New("jmap: the session has no eventSourceUrl")
	}
	u := strings.NewReplacer(
		"{types}", strings.Join(types, ","),
		"{closeafter}", "no",
		"{ping}", strconv.Itoa(pingSeconds),
	).Replace(s.EventSourceURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	// The shared client has a whole-request timeout; the stream must not.
	streamClient := *c.HTTP
	streamClient.Timeout = 0
	c.authorize(req)
	resp, err := streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &HTTPError{Status: resp.StatusCode, Body: string(b)}
	}
	if onConnect != nil {
		onConnect()
	}
	return readEvents(resp.Body, func(name, data string) {
		if name != "state" {
			return
		}
		var sc StateChange
		if json.Unmarshal([]byte(data), &sc) == nil && sc.Changed != nil {
			onChange(sc)
		}
	})
}

// readEvents parses a text/event-stream body. Each event is dispatched with
// its name ("message" when unnamed) and its data lines joined by newlines.
func readEvents(r io.Reader, dispatch func(name, data string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	name := ""
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(data) > 0 {
				if name == "" {
					name = "message"
				}
				dispatch(name, strings.Join(data, "\n"))
			}
			name, data = "", nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			name = value
		case "data":
			data = append(data, value)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}
