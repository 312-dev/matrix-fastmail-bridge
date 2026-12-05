package connector

import (
	"context"
	"errors"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/util/dbutil"
)

func newTestStore(t *testing.T) *store {
	t.Helper()
	db, err := dbutil.NewWithDialect(":memory:", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	db.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err = ensureSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return &store{db: db, loginID: "u1"}
}

func TestAddressBelongsToOneRoom(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if err := s.putAddress(ctx, "card:C1", "Alice@Example.com", sourceCard); err != nil {
		t.Fatal(err)
	}
	if err := s.putAddress(ctx, "card:C1", "alice@work.example.com", sourceAdded); err != nil {
		t.Fatal(err)
	}
	if err := s.putAddress(ctx, "card:C2", "alice@example.com", sourceCard); !errors.Is(err, errAddressTaken) {
		t.Errorf("same address in a second room: %v", err)
	}
	p, err := s.portalForAddress(ctx, "ALICE@example.com")
	if err != nil || p != "card:C1" {
		t.Errorf("lookup %q %v", p, err)
	}
	rows, _ := s.addresses(ctx, "card:C1")
	if len(rows) != 2 || rows[0].Address != "alice@example.com" || rows[1].Source != sourceAdded {
		t.Errorf("rows %+v", rows)
	}
	if err = s.putAddress(ctx, "card:C1", "alice@work.example.com", sourceCard); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.addresses(ctx, "card:C1")
	if rows[1].Source != sourceCard {
		t.Errorf("source not updated: %+v", rows)
	}
	_ = s.deleteAddress(ctx, "card:C1", "alice@example.com")
	if p, _ = s.portalForAddress(ctx, "alice@example.com"); p != "" {
		t.Errorf("deleted address still maps to %q", p)
	}
	if err = s.putAddress(ctx, "card:C1", "not an address", sourceSeen); err == nil {
		t.Error("accepted a non-address")
	}
}

func TestGroupAndThreadLookups(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	key := groupKey([]string{"card:C1", "mailto:bob@example.net"})
	if key != groupKey([]string{"mailto:bob@example.net", "card:C1"}) {
		t.Error("group key depends on order")
	}
	_ = s.putGroup(ctx, "group:x", []string{"card:C1", "mailto:bob@example.net"})
	if p, _ := s.portalForGroup(ctx, key); p != "group:x" {
		t.Errorf("group lookup %q", p)
	}
	grown := []string{"card:C1", "mailto:bob@example.net", "mailto:dave@example.net"}
	_ = s.putGroup(ctx, "group:x", grown)
	if p, _ := s.portalForGroup(ctx, key); p != "group:x" {
		t.Errorf("old set lost its room: %q", p)
	}
	if people, _ := s.groupPeople(ctx, "group:x"); len(people) != 3 {
		t.Errorf("current people %v", people)
	}
	_ = s.putThread(ctx, "T1", "group:x")
	_ = s.putThread(ctx, "T1", "card:C1")
	if p, _ := s.portalForThread(ctx, "T1"); p != "group:x" {
		t.Errorf("a thread keeps its first room, got %q", p)
	}
	_ = s.deletePortal(ctx, "group:x")
	if p, _ := s.portalForThread(ctx, "T1"); p != "" {
		t.Errorf("thread survived portal delete: %q", p)
	}
}
