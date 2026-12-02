package pgtest

import (
	"errors"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func TestOpenIsolatesResetsAndDropsSchemas(t *testing.T) {
	var firstSchema string
	t.Run("pooled_isolation", func(t *testing.T) {
		first, second := Open(t), Open(t)
		ctx := t.Context()
		var s1, s2 string
		if err := first.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&s1); err != nil {
			t.Fatal(err)
		}
		if err := second.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&s2); err != nil {
			t.Fatal(err)
		}
		if s1 == s2 {
			t.Fatalf("both stores use schema %s", s1)
		}
		firstSchema = s1
		if err := first.SetSetting(ctx, "same-key", "first"); err != nil {
			t.Fatal(err)
		}
		if err := second.SetSetting(ctx, "same-key", "second"); err != nil {
			t.Fatal(err)
		}
		if value, err := first.GetSetting(ctx, "same-key"); err != nil || value != "first" {
			t.Fatalf("first store setting = %q, err = %v", value, err)
		}
	})

	// After the first subtest finishes, pooled slot should reset cleanly on reuse.
	reused := Open(t)
	var reusedSchema string
	if err := reused.Pool().QueryRow(t.Context(), "SELECT current_schema()").Scan(&reusedSchema); err != nil {
		t.Fatal(err)
	}
	if value, err := reused.GetSetting(t.Context(), "same-key"); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("expected clean reset on reused schema %s (prev %s), got %q err=%v", reusedSchema, firstSchema, value, err)
	}

	var isolatedSchema string
	t.Run("isolated_drop", func(t *testing.T) {
		isolated := OpenIsolated(t)
		if err := isolated.Pool().QueryRow(t.Context(), "SELECT current_schema()").Scan(&isolatedSchema); err != nil {
			t.Fatal(err)
		}
	})
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	var dropped bool
	if err := db.QueryRow(t.Context(), "SELECT to_regnamespace($1) IS NULL", isolatedSchema).Scan(&dropped); err != nil || !dropped {
		t.Fatalf("isolated schema %s dropped = %t, err = %v", isolatedSchema, dropped, err)
	}
}
