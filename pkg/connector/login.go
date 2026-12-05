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

package connector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

// One flow with one step: paste a Fastmail API token. The bot's login
// command and the provisioning API's /v3/login both drive it.
const loginFlowToken = "token"

var (
	errLoginBadToken = bridgev2.RespError{ErrCode: "NET.GRAYSONS.FASTMAIL.BAD_TOKEN", Err: "Fastmail rejected the token", StatusCode: http.StatusUnauthorized}
	errLoginNoToken  = bridgev2.RespError{ErrCode: "NET.GRAYSONS.FASTMAIL.NO_TOKEN", Err: "Paste a Fastmail API token", StatusCode: http.StatusBadRequest}
)

// requiredScopes are the token scopes the bridge needs, by JMAP capability,
// with the names Fastmail's token page uses.
var requiredScopes = []struct{ capability, name string }{
	{jmap.CapMail, "Email"},
	{jmap.CapSubmission, "Email submission"},
	{jmap.CapContacts, "Contacts"},
}

func (ec *EmailConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{{
		Name:        "API token",
		Description: "Paste a Fastmail API token with Email, Email submission and Contacts access",
		ID:          loginFlowToken,
	}}
}

func (ec *EmailConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != loginFlowToken {
		return nil, bridgev2.ErrInvalidLoginFlowID
	}
	return &TokenLogin{User: user, Main: ec}, nil
}

// checkToken opens a session with token and confirms it carries every
// scope the bridge uses.
func (ec *EmailConnector) checkToken(ctx context.Context, token string) (*jmap.Session, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errLoginNoToken
	}
	s, err := ec.newMailAPI(token).Session(ctx)
	if errors.Is(err, jmap.ErrUnauthorized) {
		return nil, errLoginBadToken
	} else if err != nil {
		return nil, fmt.Errorf("failed to reach Fastmail: %w", err)
	}
	var missing []string
	for _, scope := range requiredScopes {
		if !s.HasCapability(scope.capability) {
			missing = append(missing, scope.name)
		}
	}
	if len(missing) > 0 {
		return nil, bridgev2.RespError{
			ErrCode:    "NET.GRAYSONS.FASTMAIL.MISSING_SCOPE",
			Err:        "The token lacks access to: " + strings.Join(missing, ", ") + ". Create one with Email (full), Email submission and Contacts.",
			StatusCode: http.StatusBadRequest,
		}
	}
	return s, nil
}

type TokenLogin struct {
	User *bridgev2.User
	Main *EmailConnector
}

var _ bridgev2.LoginProcessUserInput = (*TokenLogin)(nil)

func (tl *TokenLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeUserInput,
		StepID: "net.graysons.fastmail.login.token",
		Instructions: "In Fastmail, open Settings, Privacy & Security, Manage API tokens, and create a token " +
			"with Email (full access), Email submission and Contacts. Paste it here.",
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{{
				Type:        bridgev2.LoginInputFieldTypeToken,
				ID:          "token",
				Name:        "API token",
				Description: "A Fastmail API token, starting with fmu1-",
			}},
		},
	}, nil
}

func (tl *TokenLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	token := strings.TrimSpace(input["token"])
	s, err := tl.Main.checkToken(ctx, token)
	if err != nil {
		return nil, err
	}
	accountID := s.AccountID(jmap.CapMail)
	ul, err := tl.User.NewLogin(ctx, &database.UserLogin{
		ID:         makeUserLoginID(accountID),
		RemoteName: s.Username,
		RemoteProfile: status.RemoteProfile{
			Email: s.Username,
			Name:  s.Username,
		},
		Metadata: &UserLoginMetadata{Token: token, AccountID: accountID},
	}, &bridgev2.NewLoginParams{DeleteOnConflict: true})
	if err != nil {
		return nil, fmt.Errorf("failed to save login: %w", err)
	}
	go ul.Client.Connect(ul.Log.WithContext(tl.Main.Bridge.BackgroundCtx))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       "net.graysons.fastmail.login.complete",
		Instructions: fmt.Sprintf("Logged in as %s", s.Username),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: ul.ID,
			UserLogin:   ul,
		},
	}, nil
}

func (tl *TokenLogin) Cancel() {}
