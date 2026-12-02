package pgtest

import "testing"

func TestOpenIsolatesAndDropsSchemas(t *testing.T) {
	var schemas [2]string
	t.Run("stores", func(t *testing.T) {
		first, second := Open(t), Open(t)
		ctx := t.Context()
		if err := first.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&schemas[0]); err != nil {
			t.Fatal(err)
		}
		if err := second.Pool().QueryRow(ctx, "SELECT current_schema()").Scan(&schemas[1]); err != nil {
			t.Fatal(err)
		}
		if schemas[0] == schemas[1] {
			t.Fatalf("both stores use schema %s", schemas[0])
		}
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
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range schemas {
		var dropped bool
		if err := db.QueryRow(t.Context(), "SELECT to_regnamespace($1) IS NULL", schema).Scan(&dropped); err != nil || !dropped {
			t.Fatalf("schema %s dropped = %t, err = %v", schema, dropped, err)
		}
	}
}
