package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MarkRosemaker/openapi"
)

// schema is the schema the JSON s describes.
func schema(t *testing.T, s string) *openapi.Schema {
	t.Helper()

	var out openapi.Schema
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}

	return &out
}

// An enum is named one for one, and a change upstream fails rather than being named wrong or overwritten.
func TestNameEnum(t *testing.T) {
	s := schema(t, `{"type": "string", "enum": ["a", "b"]}`)
	if err := nameEnum(s, "A", "B"); err != nil {
		t.Fatal(err)
	}

	if got := string(s.Extensions); !strings.Contains(got, `"x-enum-varnames":["A","B"]`) {
		t.Errorf("extensions = %s, want the names", got)
	}

	if err := nameEnum(schema(t, `{"type": "string", "enum": ["a", "b", "c"]}`), "A", "B"); err == nil ||
		!strings.Contains(err.Error(), "has 3 values, want 2") {
		t.Errorf("a value added upstream: %v, want it reported", err)
	}

	if err := nameEnum(s, "A", "B"); err == nil || !strings.Contains(err.Error(), "already has extensions") {
		t.Errorf("extensions there already: %v, want them reported, not overwritten", err)
	}
}

// An error schema gives its codes and statuses, and one shaped otherwise fails, saying where.
func TestCollectError(t *testing.T) {
	const common = "Error"

	codes, statuses := &jsonSet{}, &jsonSet{}

	ok := schema(t, `{"oneOf": [{"allOf": [{"$ref": "#/components/schemas/Error"}, {"type": "object", "properties": {
		"code": {"type": "string", "enum": ["object_not_found"]},
		"status": {"type": "integer", "enum": [404]},
		"additional_data": {"type": "object"}
	}}]}]}`)
	if err := collectError(ok, common, codes, statuses); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, schema, want string }{
		{
			"a property it would not keep",
			`{"allOf": [{"$ref": "#/components/schemas/Error"}, {"type": "object", "properties": {"hint": {"type": "string"}}}]}`,
			`allOf[1].properties["hint"]: unexpected property`,
		},
		{
			"not the common error",
			`{"allOf": [{"$ref": "#/components/schemas/Other"}, {"type": "object"}]}`,
			"allOf: want Error and one schema",
		},
		{
			"in an alternative",
			`{"oneOf": [{"type": "object"}]}`,
			"oneOf[0].allOf: want Error and one schema",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := collectError(schema(t, tc.schema), common, &jsonSet{}, &jsonSet{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// The version is pinned to the recordings', and fails where they disagree or the specification no longer lists it.
func TestPinVersion(t *testing.T) {
	record := func(t *testing.T, versions ...string) {
		t.Helper()

		var ias []string
		for _, v := range versions {
			ias = append(ias, `{"request": {"method": "GET", "url": "https://api.notion.com/v1/users/me", "header": {"Notion-Version": "`+
				v+`"}}, "response": {"statusCode": 200}}`)
		}

		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "api"), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, "api", "interactions.json"), []byte("["+strings.Join(ias, ",")+"]"), 0o644); err != nil {
			t.Fatal(err)
		}

		t.Chdir(dir)
	}

	t.Run("pinned", func(t *testing.T) {
		record(t, "2026-12-01", "2026-12-01")

		s := schema(t, `{"type": "string", "enum": ["2026-03-11", "2026-12-01"]}`)
		if err := pinVersion(s); err != nil {
			t.Fatal(err)
		}

		if len(s.Enum) != 1 || string(s.Enum[0]) != `"2026-12-01"` {
			t.Errorf("enum = %s, want the recordings' version alone", s.Enum)
		}
	})

	t.Run("recordings disagree", func(t *testing.T) {
		record(t, "2026-03-11", "2026-12-01")

		if err := pinVersion(schema(t, `{"type": "string", "enum": ["2026-03-11", "2026-12-01"]}`)); err == nil ||
			!strings.Contains(err.Error(), "want one") {
			t.Errorf("got %v, want the two versions reported", err)
		}
	})

	t.Run("no longer listed", func(t *testing.T) {
		record(t, "2026-12-01")

		if err := pinVersion(schema(t, `{"type": "string", "enum": ["2027-01-01"]}`)); err == nil ||
			!strings.Contains(err.Error(), "2026-12-01, of the recordings, is no longer listed") {
			t.Errorf("got %v, want the version reported", err)
		}
	})
}

// A failure is reported where in the specification it is.
func TestPropertyErr(t *testing.T) {
	err := propertyErr("Page", "icon", os.ErrNotExist)
	if want := `components.schemas["Page"].properties["icon"]`; !strings.Contains(err.Error(), want) {
		t.Errorf("got %q, want it at %s", err, want)
	}
}
