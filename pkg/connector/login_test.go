package connector

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/312-dev/matrix-fastmail-bridge/pkg/jmap"
)

func TestLoginFlowIsOneTokenStep(t *testing.T) {
	ec := &EmailConnector{}
	flows := ec.GetLoginFlows()
	if len(flows) != 1 || flows[0].ID != loginFlowToken {
		t.Fatalf("flows %+v", flows)
	}
	proc, err := ec.CreateLogin(context.Background(), nil, loginFlowToken)
	if err != nil {
		t.Fatal(err)
	}
	step, err := proc.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if step.Type != bridgev2.LoginStepTypeUserInput || len(step.UserInputParams.Fields) != 1 {
		t.Fatalf("step %+v", step)
	}
	f := step.UserInputParams.Fields[0]
	if f.ID != "token" || f.Type != bridgev2.LoginInputFieldTypeToken {
		t.Errorf("field %+v", f)
	}
	if _, err = ec.CreateLogin(context.Background(), nil, "other"); !errors.Is(err, bridgev2.ErrInvalidLoginFlowID) {
		t.Errorf("unknown flow: %v", err)
	}
}

func TestCheckTokenNeedsAllCapabilities(t *testing.T) {
	fm := newFakeMail()
	ec := &EmailConnector{newMailAPI: func(token string) MailAPI { return fm }}
	s, err := ec.checkToken(context.Background(), " tok ")
	if err != nil || s.Username != "me@example.org" {
		t.Fatalf("good token: %v", err)
	}
	delete(fm.session.Capabilities, jmap.CapContacts)
	_, err = ec.checkToken(context.Background(), "tok")
	var re bridgev2.RespError
	if !errors.As(err, &re) || re.ErrCode != "NET.GRAYSONS.FASTMAIL.MISSING_SCOPE" || !strings.Contains(re.Err, "Contacts") {
		t.Errorf("missing contacts: %v", err)
	}
	fm.session.Capabilities[jmap.CapContacts] = json.RawMessage("{}")
	if _, err = ec.checkToken(context.Background(), "  "); err == nil {
		t.Error("empty token accepted")
	}
}
