package jobs

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mathprover/internal/auth"
)

func openHistory(t *testing.T) (*History, *auth.KeyStore) {
	t.Helper()
	store, err := auth.OpenKeyStore(filepath.Join(t.TempDir(), "quod.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h, err := NewHistory(store.DB())
	if err != nil {
		t.Fatal(err)
	}
	return h, store
}

func ownedBy(id string, p auth.Principal) *Job {
	j := newJob(id, "x", Options{}, 1)
	j.Submitter, j.owner = p, p
	return j
}

func TestInterruptedJobIsFailed(t *testing.T) {
	h, store := openHistory(t)
	j := ownedBy("a", auth.Principal{ID: "github:1", KeepHistory: true})
	if err := h.save(j); err != nil {
		t.Fatal(err)
	}
	h, err := NewHistory(store.DB()) // the next server process
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.load("a")
	if err != nil {
		t.Fatal(err)
	}
	if v := got.View(false); v.State != StateFailed || v.Error == "" {
		t.Errorf("view = %+v", v)
	}
	if evs, _, done := got.Since(0); !done || evs[len(evs)-1].State != StateFailed {
		t.Errorf("events = %+v, done %v", evs, done)
	}
	if l, _ := h.list("github:1", 10); len(l) != 1 || l[0].State != StateFailed {
		t.Errorf("list = %+v", l)
	}
}

func TestDeleteActiveAndDeleted(t *testing.T) {
	h, _ := openHistory(t)
	m := &Manager{deps: Deps{History: h}, jobs: map[string]*Job{}}
	j := ownedBy("a", auth.Principal{ID: "github:1", KeepHistory: true})
	m.jobs["a"] = j
	m.save(j)
	if err := m.Delete("github:1", "a"); !errors.Is(err, ErrActive) {
		t.Errorf("active: %v", err)
	}
	j.finish(nil, nil, false)
	if err := m.Delete("github:2", "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner: %v", err)
	}
	if err := m.Delete("github:1", "a"); err != nil {
		t.Fatal(err)
	}
	m.save(j) // the final save may come after the delete
	if _, err := m.Get("a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted job came back: %v", err)
	}
}

func TestHistoryKeepsTheNewest(t *testing.T) {
	h, _ := openHistory(t)
	p := auth.Principal{ID: "github:1", KeepHistory: true}
	h.max = 3
	for i := range h.max + 2 {
		j := ownedBy(newID(), p)
		j.Created = time.Unix(int64(i), 0)
		if err := h.save(j); err != nil {
			t.Fatal(err)
		}
	}
	l, err := h.list(p.ID, 10)
	if err != nil || len(l) != h.max || l[len(l)-1].Created.Unix() != 2 {
		t.Errorf("%d kept, %v", len(l), err)
	}
}
