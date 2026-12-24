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

// The assistant finds what the user proved in other chats, can read it and
// build on it. It cannot reach another user's.
func TestChatSearchesMemory(t *testing.T) {
	h, c := newChatHarness(t)
	alice, bob := h.login("alice", ""), h.login("bobby1", "")
	old := h.run(alice)
	var v jobs.MemoryView
	for i := 0; i < 40 && len(v.Lemmas) == 0; i++ {
		time.Sleep(50 * time.Millisecond)
		h.call("GET", "/v1/memory", alice, "", &v)
	}
	if len(v.Lemmas) != 1 || v.Lemmas[0].Job != old {
		t.Fatalf("memory = %+v", v)
	}
	tools := func(i int) string {
		var s []string
		for _, t := range c.seen[i].Tools {
			s = append(s, t.Function.Name)
		}
		return strings.Join(s, " ")
	}
	results := func(i, n int) (out []string) {
		m := c.seen[i].Messages
		for _, r := range m[len(m)-n:] {
			out = append(out, r.Content)
		}
		return out
	}
	use := calls(`search_memory {"query":"1 = 1"}`, fmt.Sprintf(`read_job {"id":%q}`, old), fmt.Sprintf(`prove {"statement":"next","uses":[%q]}`, old))

	id := h.run(alice)
	c.script = append(c.script, use, says("Started."), says("Found."))
	h.say(alice, id, "Use what I proved last week")
	items := h.chat(alice, id)
	r := results(1, 3)
	if !strings.Contains(tools(0), "search_memory") || !strings.Contains(c.seen[0].Messages[0].Content, "The user has a memory") {
		t.Errorf("tools = %s", tools(0))
	}
	if !strings.Contains(r[0], "link: #proof/"+old+"/"+old) || !strings.Contains(r[1], "job "+old+": done") || !strings.Contains(r[2], " started") {
		t.Errorf("results = %q", r)
	}
	for _, it := range items {
		if it.Type == jobs.ItemMemory && (it.Status != "ok" || it.Text != "1 = 1" || it.Output != r[0]) {
			t.Errorf("item = %+v", it)
		}
		if it.Type == jobs.ItemJob {
			var child jobs.View
			if h.call("GET", "/v1/jobs/"+it.JobID, alice, "", &child); !strings.Contains(child.LeanFile, "namespace job_"+old[:6]+"\n") {
				t.Errorf("child = %s", child.LeanFile)
			}
		}
	}
	if len(items) != 5 {
		t.Errorf("chat = %s", shape(items))
	}

	// bob has a memory, but alice's job is not in it
	n := len(c.seen)
	id = h.run(bob)
	c.script = append(c.script, use, says("No."))
	h.say(bob, id, "Use what alice proved")
	h.chat(bob, id)
	if r = results(n+1, 3); strings.Contains(r[0], old) || !strings.HasPrefix(r[1], "error") || !strings.HasPrefix(r[2], "error") {
		t.Errorf("bob gets %q", r)
	}

	// off: no tool, and it does nothing when called all the same
	h.call("PUT", "/v1/memory", alice, `{"on":false}`, nil)
	n = len(c.seen)
	id = h.run(alice)
	c.script = append(c.script, use, says("Off."))
	h.say(alice, id, "Again")
	h.chat(alice, id)
	if r = results(n+1, 3); strings.Contains(tools(n), "search_memory") || !strings.HasPrefix(r[0], "error") || !strings.HasPrefix(r[1], "error") || !strings.HasPrefix(r[2], "error") {
		t.Errorf("off: %s %q", tools(n), r)
	}
}
