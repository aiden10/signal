package testing

import (
	"testing"
)

func TestSearchAndMemory(t *testing.T) {
	s := newTestSuite(t)
	s.History.Record(s.Phone, Data.Username, Data.TestMessageGeneric)
	recent := s.History.GetRecent(s.Phone, 5)
	if len(recent) == 0 {
		t.Fatal("expected recorded message in recent history")
	}
	t.Logf("Recent messages: %d", len(recent))
}
