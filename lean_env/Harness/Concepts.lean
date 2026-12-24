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

end Harness
