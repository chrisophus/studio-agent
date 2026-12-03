package store

import (
	"errors"
	"fmt"
	"testing"
)

type mapStore map[string]Record

func (m mapStore) Lookup(key string) (Record, error) {
	if key == "broken" {
		return Record{}, errors.New("disk on fire")
	}
	r, ok := m[key]
	if !ok {
		return Record{}, fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	return r, nil
}

func TestLookupAll(t *testing.T) {
	s := mapStore{"a": {Key: "a", Name: "Apple"}, "b": {Key: "b", Name: "Bean"}}
	recs, err := LookupAll(s, []string{"b", "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Name != "Bean" || recs[1].Name != "Apple" {
		t.Errorf("LookupAll = %+v", recs)
	}
	if _, err := LookupAll(s, []string{"a", "zz"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("LookupAll with an unknown key: err = %v", err)
	}
}

func TestExists(t *testing.T) {
	s := mapStore{"a": {Key: "a"}}
	if ok, err := Exists(s, "a"); !ok || err != nil {
		t.Errorf("Exists(a) = %v, %v", ok, err)
	}
	if ok, err := Exists(s, "zz"); ok || err != nil {
		t.Errorf("Exists(zz) = %v, %v", ok, err)
	}
	if _, err := Exists(s, "broken"); err == nil {
		t.Error("Exists(broken) gave no error")
	}
}
