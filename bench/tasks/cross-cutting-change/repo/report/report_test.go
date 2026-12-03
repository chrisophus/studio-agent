package report

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"example.com/catalog/internal/memstore"
	"example.com/catalog/store"
)

func testStore() *memstore.Mem {
	return memstore.New(
		store.Record{Key: "pen", Name: "Pen", Price: 150, Qty: 40},
		store.Record{Key: "pad", Name: "Pad", Price: 205, Qty: 5},
	)
}

func TestFormats(t *testing.T) {
	if got := Formats(); !reflect.DeepEqual(got, []string{"csv", "json", "text"}) {
		t.Errorf("Formats = %v", got)
	}
}

func TestRenderText(t *testing.T) {
	out, err := Render(testStore(), "text", []string{"pad", "pen"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "2.05") || !strings.Contains(lines[1], "Pen") {
		t.Errorf("text:\n%s", out)
	}
}

func TestRenderCSV(t *testing.T) {
	out, err := Render(testStore(), "csv", []string{"pen"})
	if err != nil || out != "key,name,price,qty\npen,Pen,150,40\n" {
		t.Errorf("csv = %q, %v", out, err)
	}
}

func TestRenderJSON(t *testing.T) {
	out, err := Render(testStore(), "json", []string{"pen", "pad"})
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); err != nil || len(items) != 2 || items[1]["name"] != "Pad" {
		t.Errorf("json = %s, %v", out, err)
	}
}

func TestRenderErrors(t *testing.T) {
	if _, err := Render(testStore(), "xml", nil); err == nil {
		t.Error("unknown format gave no error")
	}
	if _, err := Render(testStore(), "text", []string{"ink"}); err == nil {
		t.Error("unknown key gave no error")
	}
}

func TestValue(t *testing.T) {
	if v, err := Value(testStore(), []string{"pen", "pad"}); err != nil || v != 150*40+205*5 {
		t.Errorf("Value = %d, %v", v, err)
	}
}
