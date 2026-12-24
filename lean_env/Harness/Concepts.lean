import Lean

/-!
# What a statement is about

Used to pick remembered lemmas for a new statement without a model.

* `#harness_concepts foo` lists the constants in the type of `foo`, without
  instances and internal names: `HARNESS_CONCEPTS Nat.Prime HAdd.hAdd …`.
* `#harness_counts n` prints how many theorem statements of the imported
  libraries there are, and in how many each constant occurs, for those in at
  least `n`. Rare constants say more about what a statement is about. It
  takes a while; its output is kept in `internal/pipeline/concepts.txt`
  (see there).
* `#harness_dump_theorems "path"` writes what every theorem is about to
  `path`, for the server's search over Mathlib (`internal/lean/theorems.go`):
  the constants first, one per line, then an empty line, then per theorem
  `name<TAB>numbers of the constants in its conclusion<TAB>in its hypotheses`.
-/

namespace Harness

open Lean Elab Command

syntax (name := harnessConcepts) "#harness_concepts " ident : command

@[command_elab harnessConcepts]
def elabHarnessConcepts : CommandElab
  | `(#harness_concepts $id:ident) => do
    let name ← liftCoreM <| realizeGlobalConstNoOverloadWithInfo id
    let env ← getEnv
    let used := (← getConstInfo name).type.getUsedConstants.filter fun c =>
      !c.isInternalDetail && !Meta.isInstanceCore env c
    logInfo m!"HARNESS_CONCEPTS {" ".intercalate (used.map (·.toString (escape := false))).toList}"
  | _ => throwUnsupportedSyntax

syntax (name := harnessCounts) "#harness_counts " num : command

@[command_elab harnessCounts]
def elabHarnessCounts : CommandElab
  | `(#harness_counts $n:num) => do
    let (total, counts) := (← getEnv).constants.map₁.fold (init := (0, ({} : Std.HashMap Name Nat)))
      fun (total, counts) name ci =>
        if ci matches .thmInfo _ && !name.isInternalDetail then
          (total + 1, ci.type.getUsedConstants.foldl (init := counts) fun counts c =>
            counts.alter c fun k => some (k.getD 0 + 1))
        else (total, counts)
    let env ← getEnv
    let common := counts.toArray.filter fun (c, k) =>
      k ≥ n.getNat && !c.isInternalDetail && !Meta.isInstanceCore env c
    let sorted := common.qsort fun (a, j) (b, k) => j > k || (j == k && Name.lt a b)
    let lines := sorted.map fun (c, k) => s!"{k} {c.toString (escape := false)}"
    IO.println s!"{total} theorems"
    for l in lines do IO.println l
  | _ => throwUnsupportedSyntax

/-- The part of a statement after all its variables and hypotheses. -/
partial def conclusion : Expr → Expr
  | .forallE _ _ b _ => conclusion b
  | .mdata _ e => conclusion e
  | e => e

syntax (name := harnessDumpTheorems) "#harness_dump_theorems " str : command

@[command_elab harnessDumpTheorems]
def elabHarnessDumpTheorems : CommandElab
  | `(#harness_dump_theorems $path:str) => do
    let env ← getEnv
    let mut ids : Std.HashMap Name (Option Nat) := {} -- none: left out
    let mut consts : Array Name := #[]
    let mut lines : Array String := #[]
    for (name, ci) in env.constants.map₁.toList do
      unless ci matches .thmInfo _ do continue
      if name.isInternalDetail || Linter.isDeprecated env name then continue
      let last := (conclusion ci.type).getUsedConstants
      let mut concl := #[]
      let mut hyps := #[]
      for c in ci.type.getUsedConstants do
        let mut id := none
        match ids[c]? with
        | some known => id := known
        | none =>
          if !c.isInternalDetail && !Meta.isInstanceCore env c then
            id := some consts.size
            consts := consts.push c
          ids := ids.insert c id
        if let some i := id then
          if last.contains c then concl := concl.push (toString i) else hyps := hyps.push (toString i)
      lines := lines.push s!"{name.toString (escape := false)}\t{" ".intercalate concl.toList}\t{" ".intercalate hyps.toList}"
    let h ← IO.FS.Handle.mk path.getString .write
    for c in consts do h.putStrLn (c.toString (escape := false))
    h.putStrLn ""
    for l in lines do h.putStrLn l
    h.flush
    logInfo m!"HARNESS_THEOREMS_OK {lines.size}"
  | _ => throwUnsupportedSyntax

end Harness
