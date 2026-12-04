# Security

Back to the [README](../README.md).


Lean can run arbitrary code at elaboration time (`#eval`, custom
elaborators, `unsafe`), and users can steer what the LLM writes, so every
Lean process is treated as running hostile code. Defenses, outermost first:

1. **One process per job.** A job leases fresh workers and they are killed
   when it ends, never reused (`lean.Lease`). Warm spares hide the ~3 s
   startup. Mathlib's 5 GB of `.olean` files are shared through the page
   cache, so each extra worker costs ~0.5 GB of private memory.
2. **Sandbox per process** (`-sandbox bwrap`, the default), using
   bubblewrap and a systemd user scope:
   - fresh user, pid, net, ipc and uts namespaces, so there is no network
   - toolchain and `lean_env` mounted read-only, so nothing persistent can be
     tampered with (e.g. `Harness.olean`)
   - a private tmpfs `/tmp`, and no other host paths except `/usr`
   - cgroup limits: `MemoryMax` (no swap) and `TasksMax`
3. **Scrubbed environment.** Lean only sees `LEAN_*`, a toolchain-only
   `PATH` and `LD_LIBRARY_PATH`, and `HOME=/tmp`. API keys never reach it.
4. **Independent final verification** (`-verify`, on by default). The
   in-job check runs next to the job's own code, which could shadow it.
   So when a job finishes, three fresh sandboxes re-derive the result
   (`internal/lean/verify.go`, ~30 s):
   - compile the confirmed statements alone (`theorem stmt_n <sig> := sorry`,
     only `import Mathlib`), and separately compile the job's final file;
   - `leanchecker` re-checks every declaration of the job in Lean's kernel;
   - `harness_verify` (`lean_env/HarnessVerify.lean`) runs no job code. It
     checks that each `stmt_n` is a theorem whose type is identical to the
     separately compiled statement, so notation or instance tricks don't
     count. It walks the dependency closure for axioms, allowing only
     `propext`, `Classical.choice` and `Quot.sound`, without trusting
     Lean's cached axiom data. And it rejects any imported module outside
     the read-only toolchain, Mathlib or Harness locations.

   A proof the verifier rejects becomes `failed`. If verification cannot
   run, the statement is `unverified`, never `proved`.
5. **Forbidden-syntax filter** (`forbidden.go`) and the in-job axiom check.
   These give fast feedback during attempts; they are not a security
   boundary.

`internal/lean/sandbox_test.go` checks each channel against a live sandbox:
secrets, host files, `/proc`, writes to `lean_env`, network, task limits,
`/tmp` shared between workers, worker reuse, and optionally a memory bomb.

Requirements: `bwrap` with unprivileged user namespaces, and a systemd user
session for the limits. On a headless server run
`loginctl enable-linger $USER`.

Not covered: a kernel-level escape from the namespaces. Add gVisor or a
microVM for public deployments.
