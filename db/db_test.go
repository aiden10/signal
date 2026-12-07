package db

import (
	"path/filepath"
	"testing"

	"signal/models"
)

func TestSearchMessagesAndGetMessagesAround(t *testing.T) {
	database, err := NewDatabase(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("NewDatabase failed: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	_ = database.InsertMessage("g1", "Alice", "hey everyone")
	_ = database.InsertMessage("g1", "Bob", "anyone know a good ramen place in Toronto?")
	_ = database.InsertMessage("g1", "Alice", "Santouka on Dundas is amazing")
	_ = database.InsertMessage("g1", "Charlie", "seconding Santouka")
	_ = database.InsertMessage("g2", "Bob", "ramen in another group")

	matches, err := database.SearchMessages("g1", "ramen toronto", "", 10)
	if err != nil {
		t.Fatalf("SearchMessages failed: %v", err)
	}
	if len(matches) != 1 || matches[0].Author != "Bob" {
		t.Fatalf("matches = %#v, want 1 match from Bob", matches)
	}

	around, err := database.GetMessagesAround("g1", matches[0].ID, 1, 2)
	if err != nil {
		t.Fatalf("GetMessagesAround failed: %v", err)
	}
	if len(around) != 4 {
		t.Fatalf("around len = %d, want 4: %#v", len(around), around)
	}
	if around[0].Text != "hey everyone" || around[3].Text != "seconding Santouka" {
		t.Errorf("unexpected chronological ordering: %#v", around)
	}
}

func TestGroupMemoryAndMonthlyAPIUsage(t *testing.T) {
	database, err := NewDatabase(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("NewDatabase failed: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	updated, err := database.AppendGroupMemory("g1", "- Aiden lives in Toronto")
	if err != nil {
		t.Fatalf("AppendGroupMemory failed: %v", err)
	}
	updated, err = database.AppendGroupMemory("g1", "- Sam likes sushi")
	if err != nil {
		t.Fatalf("AppendGroupMemory 2 failed: %v", err)
	}
	if updated != "- Aiden lives in Toronto\n- Sam likes sushi" {
		t.Errorf("memory = %q", updated)
	}

	_ = database.InsertAPIUsage(models.APIUsage{
		YearMonth:      "2026-12",
		Model:          "gemini-4-hydrogen",
		InputTokens:    1000,
		CachedTokens:   200,
		OutputTokens:   300,
		ThoughtsTokens: 100,
		CostUSD:        0.005,
	})
	_ = database.InsertAPIUsage(models.APIUsage{
		YearMonth:    "2026-12",
		Model:        "gemini-4-hydrogen",
		InputTokens:  2000,
		OutputTokens: 500,
		CostUSD:      0.010,
	})
	_ = database.InsertAPIUsage(models.APIUsage{
		YearMonth:    "2026-11",
		Model:        "gemini-4-hydrogen",
		InputTokens:  9999,
		OutputTokens: 9999,
		CostUSD:      1.000,
	})

	summary, err := database.GetMonthlyAPIUsage("2026-12")
	if err != nil {
		t.Fatalf("GetMonthlyAPIUsage failed: %v", err)
	}
	if summary.CallCount != 2 || summary.InputTokens != 3000 || summary.CachedTokens != 200 || summary.OutputTokens != 800 || summary.ThoughtsTokens != 100 {
		t.Errorf("unexpected summary: %#v", summary)
	}
	if summary.CostUSD < 0.0149 || summary.CostUSD > 0.0151 {
		t.Errorf("CostUSD = %f, want 0.015", summary.CostUSD)
	}
}
