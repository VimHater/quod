package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"mathprover/internal/jobs"
)

func TestLemmaMemory(t *testing.T) {
	h := newLoginHarness(t)
	alice, bob := h.login("alice", ""), h.login("bobby1", "")
	view := func(tok string) (v jobs.MemoryView) {
		t.Helper()
		if code := h.call("GET", "/v1/memory", tok, "", &v); code != 200 {
			t.Fatalf("memory: %d", code)
		}
		return v
	}
	wait := func(tok string, n int) jobs.MemoryView {
		t.Helper()
		v := view(tok)
		for i := 0; i < 40 && len(v.Lemmas) != n; i++ { // stored just after the job ends
			time.Sleep(50 * time.Millisecond)
			v = view(tok)
		}
		if len(v.Lemmas) != n {
			t.Fatalf("%d lemmas, want %d", len(v.Lemmas), n)
		}
		return v
	}
	var models jobs.ModelChoices
	if h.call("GET", "/v1/models", alice, "", &models); !models.Memory {
		t.Error("memory not offered to a signed-in user")
	}

	first := h.run(alice)
	v := wait(alice, 1)
	if l := v.Lemmas[0]; !v.On || l.Chat != first || l.Text == "" || l.Signature != ": 1 = 1" || l.Disproved {
		t.Errorf("memory = %+v", v)
	}
	// the next job has it at hand; the same statement is not stored twice
	second := h.run(alice)
	time.Sleep(20 * time.Millisecond)
	wait(alice, 1)
	if n := len(view(bob).Lemmas); n != 0 {
		t.Errorf("another user sees %d", n)
	}
	if code := h.call("DELETE", fmt.Sprintf("/v1/memory/%d", v.Lemmas[0].ID), bob, "", nil); code != 404 {
		t.Errorf("another user deletes: %d", code)
	}

	// deleting the chat it comes from deletes it, another chat does not
	h.call("DELETE", "/v1/jobs/"+second, alice, "", nil)
	wait(alice, 1)
	if code := h.call("DELETE", "/v1/jobs/"+first, alice, "", nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
	wait(alice, 0)

	// off: nothing is added, and what is stored stays
	h.run(alice)
	wait(alice, 1)
	if code := h.call("PUT", "/v1/memory", alice, `{"on":false}`, nil); code != 204 || view(alice).On || !view(bob).On {
		t.Errorf("turn off: %d", code)
	}
	if h.call("DELETE", "/v1/memory", alice, "", nil) != 204 {
		t.Error("delete all")
	}
	h.run(alice)
	time.Sleep(20 * time.Millisecond)
	wait(alice, 0)
	if h.call("PUT", "/v1/memory", alice, `{"on":true}`, nil); !view(alice).On {
		t.Error("not on again")
	}
	h.run(alice)
	wait(alice, 1)
	h.restart()
	id := wait(alice, 1).Lemmas[0].ID
	if h.call("DELETE", fmt.Sprintf("/v1/memory/%d", id), alice, "", nil) != 204 || h.call("DELETE", "/v1/memory/x", alice, "", nil) != 404 {
		t.Error("delete one")
	}
	wait(alice, 0)
	for _, body := range []string{"", "{}", `{"on":1}`, strings.Repeat("x", 2000)} {
		if code := h.call("PUT", "/v1/memory", alice, body, nil); code != 400 {
			t.Errorf("%.10q: %d", body, code)
		}
	}

	visitor, _ := h.session("")
	if code := h.call("GET", "/v1/memory", visitor, "", nil); code != 403 {
		t.Errorf("visitor: %d", code)
	}
	models = jobs.ModelChoices{}
	if h.call("GET", "/v1/models", visitor, "", &models); models.Memory {
		t.Error("memory offered to a visitor")
	}
	h.run(visitor)
}
