package jobs

import (
	"testing"

	"mathprover/internal/auth"
	"mathprover/internal/pipeline"
)

// A lemma from memory leads back to the chat and job that proved it.
func TestMemoryKeepsTheSource(t *testing.T) {
	h, store := openHistory(t)
	if _, err := store.DB().Exec(`INSERT INTO lemmas (owner, chat, job, name, text, signature, same, concepts, code, disproved, created_at)
		VALUES ('github:1', 'chat1', 'abcdefgh', 'stmt_1_false', 'x', ': ¬ 1 = 2', 's', 'Nat Odd', 'code', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	p := auth.Principal{ID: "github:1", KeepHistory: true}
	m := &Manager{deps: Deps{History: h}}
	if on, _ := m.memoryFor(ownedBy("a", p)); on {
		t.Error("memory of an unknown user is on")
	}
	if _, err := store.DB().Exec(`INSERT INTO users (id, provider, subject, created_at, last_login_at) VALUES ('github:1', 'github', '1', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	on, mem := m.memoryFor(ownedBy("a", p))
	if !on || len(mem) != 1 {
		t.Fatalf("%v %+v", on, mem)
	}
	l := mem[0].Earlier.Lemmas[0]
	if l.Chat != "chat1" || l.Job != "abcdefgh" || l.Name != "job_abcdef.stmt_1_false" || l.Text != pipeline.FalseText("x") {
		t.Errorf("lemma = %+v", l)
	}
}
