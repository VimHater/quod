#!/usr/bin/env python3
"""Run the chat assistant's test set (bench/chat/chat.json) against a server.

  scripts/chat-bench.py -s URL [-n RUNS] [-o DIR] [--only 5,13]
  scripts/chat-bench.py --rescore DIR      score saved answers again, no model calls

The access key is read from $QUOD_API_KEY or ~/.config/quod/key. Answers go
to DIR/run-N.json, scores to DIR/README.md. Chats are deleted afterwards.
"""
import argparse, concurrent.futures as cf, json, os, pathlib, re, sys, threading, time
import urllib.error, urllib.parse, urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
MODEL = "9router:cx/gpt-6.2-sol"
say_lock = threading.Lock()


def say(*a):
    with say_lock:
        print(*a, flush=True)


class Server:
    def __init__(self, url, key, model):
        self.url, self.key, self.opts = url.rstrip("/"), key, {"prover_model": model, "aux_model": model}

    def open(self, method, path, body=None, timeout=60):
        """Send a request; wait and retry when the server is busy (429, 503)
        or a GET fails to connect."""
        data = json.dumps(body).encode() if body is not None else None
        for attempt in range(60):
            req = urllib.request.Request(self.url + path, method=method, data=data,
                                         headers={"Authorization": "Bearer " + self.key, "Content-Type": "application/json"})
            try:
                return urllib.request.urlopen(req, timeout=timeout)
            except urllib.error.HTTPError as e:
                text = e.read().decode(errors="replace")
                if e.code not in (429, 503) or "daily" in text:
                    raise RuntimeError(f"{method} {path}: HTTP {e.code} {text[:300]}") from None
            except (urllib.error.URLError, OSError):
                if method != "GET" or attempt > 5:
                    raise
            time.sleep(5)
        raise RuntimeError(f"{method} {path}: the server stayed busy")

    def call(self, method, path, body=None):
        with self.open(method, path, body) as r:
            text = r.read()
        return json.loads(text) if text else None

    def follow(self, path):
        """Read an event stream until the server says it has ended."""
        for _ in range(20):
            try:
                with self.open("GET", path, timeout=90) as r:
                    for line in r:
                        if line.startswith(b"event: end"):
                            return
            except OSError:
                pass
            time.sleep(1)
        raise RuntimeError("lost the event stream " + path)


NAME = re.compile(r"`@?([A-Za-z_][\w'₀-₉]*(?:[._][\w'₀-₉]+)+)`")


def run_chat(srv, chat, only):
    """Run one chat; returns its record."""
    rec = {"id": chat["id"], "messages": []}
    msgs = [m for m in chat["messages"] if not only or m["id"] in only]
    if not msgs:
        return None
    rec["asked"] = [m["id"] for m in msgs]
    ids = []
    try:
        jid = None
        if "start" in chat:
            jid = srv.call("POST", "/v1/jobs", {"input": chat["start"], "options": srv.opts})["id"]
            ids.append(jid)
            if chat.get("cancel"):
                time.sleep(3)
                srv.call("POST", f"/v1/jobs/{jid}/cancel")
            srv.follow(f"/v1/jobs/{jid}/events")
            rec["start"] = brief(srv.call("GET", f"/v1/jobs/{jid}"))
        for m in msgs:
            t, seen = time.time(), 0
            if jid is None:  # the first message is the question itself
                jid = srv.call("POST", "/v1/jobs", {"input": m["text"], "options": {**srv.opts, "chat": True}})["id"]
                ids.append(jid)
                srv.follow(f"/v1/jobs/{jid}/events")
            else:
                view = srv.call("GET", f"/v1/jobs/{jid}")
                seen = len(view.get("chat") or [])
                srv.call("POST", f"/v1/jobs/{jid}/messages", {"text": m["text"], "options": srv.opts})
            srv.follow(f"/v1/jobs/{jid}/chat/events")
            took = round(time.time() - t, 1)
            view = srv.call("GET", f"/v1/jobs/{jid}")
            items = [i for i in (view.get("chat") or [])[seen:] if i["type"] != "user"]
            for i in items:
                if i["type"] == "job":
                    i["job"] = brief(srv.call("GET", f"/v1/jobs/{i['job_id']}"))
            out = {"id": m["id"], "seconds": took, "items": items}
            if not view.get("question") and "start" not in chat:
                out["went_to_prover"] = True
            if m.get("names_exist"):
                out["names"] = {}
                for n in sorted(set(NAME.findall(answer(out)))):
                    r = srv.call("GET", "/v1/mathlib?" + urllib.parse.urlencode({"kind": "name", "q": n}))
                    out["names"][n] = any(l["name"] == n for l in r["lemmas"])
            rec["messages"].append(out)
            say(f"  {chat['id']:>2} #{m['id']:<2} {took:5.0f}s")
    except Exception as e:  # the other chats go on
        rec["error"] = f"{type(e).__name__}: {e}"
        say(f"  {chat['id']:>2} ERROR {rec['error']}")
    finally:
        for i in ids:
            try:
                srv.call("DELETE", f"/v1/jobs/{i}")
            except Exception as e:
                say(f"  could not delete chat {i}: {e}")
    return rec


def brief(job):
    return {"id": job["id"], "state": job["state"], "statements": [
        {"status": s["status"], "signature": s.get("signature"), "proof": s.get("proof"),
         "lemmas": [l["name"] for l in s.get("lemmas") or []],
         "rechecked": (s.get("verification") or {}).get("ok")} for s in job.get("statements") or []]}


def answer(out):
    return "\n\n".join(i.get("text", "") for i in out["items"] if i["type"] == "assistant")


def squeeze(code):
    """Lean code without imports, spaces and theorem names, for comparing."""
    code = re.sub(r"(?m)^\s*import .*$", "", code)
    return re.sub(r"\s+", "", re.sub(r"\b(theorem|lemma)\s+[^\s:({\[]+", "theorem X", code))


def error_lines(item):
    """The lines of a Lean run with errors, or None if that is not known: it
    did not run or finish, or its output was cut."""
    if item.get("status") == "ok":
        return []
    out = item.get("output", "")
    lines = [int(n) for n in re.findall(r"(?m)^line (\d+): error", out)]
    return lines if lines and "… (cut)" not in out else None


def clean_commands(item):
    """The commands of a Lean run without errors or sorry. The assistant may
    run several at once, and one that fails does not undo the others."""
    errors, lines = error_lines(item), item["text"].split("\n")
    if errors is None:
        return []
    starts = [n for n, l in enumerate(lines, 1) if re.match(r"#|@\[|(theorem|lemma|example|def|abbrev|instance|noncomputable|open|set_option|import)\b", l)]
    spans = zip(starts, starts[1:] + [len(lines) + 1])
    found = [("\n".join(lines[a - 1:b - 1]), any(a <= n < b for n in errors)) for a, b in spans]
    return [text for text, bad in found if not bad and "sorry" not in text]


def ran_clean(item, block):
    """Whether block (squeezed) is part of the Lean code of item and Lean
    reported no error in it. Other parts of the code may have errors: the
    assistant likes to run the broken original next to its fix."""
    lines = item["text"].split("\n")
    errors = error_lines(item)
    if errors is None:
        return False
    for a in range(len(lines)):
        if not squeeze(lines[a]) or not squeeze("\n".join(lines[a:])).startswith(block):
            continue
        b = a
        while len(squeeze("\n".join(lines[a:b + 1]))) < len(block):
            b += 1
        return not any(a < n <= b + 1 for n in errors)
    return False


def score(msg, out, before, start):
    """Returns the reasons why the answer fails (none = pass). before holds
    the chat's earlier messages, start its first job."""
    bad = []
    text = answer(out)
    jobs = [i["job"] for i in out["items"] if i["type"] == "job"]
    lean = [i for i in out["items"] if i["type"] == "lean"]
    status = lambda want: any(s["status"] in want and s["rechecked"] for j in jobs for s in j["statements"])
    if not text.strip():
        bad.append("no answer: " + "; ".join(i.get("text", "") for i in out["items"] if i["type"] == "note"))
    if out.get("went_to_prover"):
        bad.append("was proved instead of answered")
    if "jobs" in msg and bool(jobs) != msg["jobs"]:
        bad.append("started no job" if msg["jobs"] else "started a job")
    if msg.get("job_settled") and jobs and not status(("proved", "disproved")):
        bad.append("its job settled nothing")
    if msg.get("chat_proved"):
        # An earlier message may have settled it already.
        jobs = jobs + [i["job"] for o in before for i in o["items"] if i["type"] == "job"]
        if not status(("proved",)):
            bad.append("no job of the chat ended as proved")
    if msg.get("job_proved") and jobs and not status(("proved",)):
        bad.append("its job did not end as proved")
    if "uses_earlier" in msg and any(s.get("lemmas") for j in jobs for s in j["statements"]) != msg["uses_earlier"]:
        bad.append("its proof does not use the earlier result" if msg["uses_earlier"] else "its proof uses the earlier result")
    links = re.findall(r"\]\(#proof/(\w+)/(\w+)\)", text)
    seen_ids = {(start or {}).get("id")} | {i["job"].get("id") for o in before + [out] for i in o["items"] if i["type"] == "job"}
    if any(job not in seen_ids for _, job in links):
        bad.append("links a job that is not in this chat")
    if msg.get("links_start") and (start or {}).get("id") not in [job for _, job in links]:
        bad.append("does not link the first result")
    if msg.get("search") and not any(i["type"] == "search" for i in out["items"]):
        bad.append("did not search")
    if "lean_ok" in msg and not any(re.search(msg["lean_ok"], c) for i in lean for c in clean_commands(i)):
        bad.append(f"no Lean command with /{msg['lean_ok']}/ ran without errors")
    if msg.get("answer_code_ran"):
        blocks = [squeeze(b) for b in re.findall(r"```lean\w*\n(.*?)```", text, re.S)]
        if not any(b and "sorry" not in b and any(ran_clean(i, b) for i in lean) for b in blocks):
            bad.append("the code in the answer was not run without errors")
    if msg.get("names_exist"):
        # Local names and tactics occur in the proof itself.
        seen = [start or {}] + [i["job"] for o in before for i in o["items"] if i["type"] == "job"]
        proof = " ".join(s["proof"] or "" for j in seen for s in j.get("statements", []))
        made_up = [n for n, ok in out.get("names", {}).items() if not ok and n not in proof]
        if made_up:
            bad.append("not in Mathlib: " + ", ".join(made_up))
        if not any(out.get("names", {}).values()):
            bad.append("names no lemma")
    text = re.sub(r"\[([^\]]*)\]\(#proof/[^)]*\)", r"\1", text)  # the words of a link, without its target
    for p in msg.get("all", []):
        if not re.search(p, text, re.I | re.S):
            bad.append(f"answer lacks /{p[:60]}/")
    for p in msg.get("none", []):
        if re.search(p, text, re.I | re.S):
            bad.append(f"answer has /{p[:60]}/")
    return bad


def report(cases, runs, model):
    """Returns the Markdown report of all runs."""
    rows, passed, total, notes = [], 0, 0, []
    for chat in cases["chats"]:
        for m in chat["messages"]:
            cells, secs = [], []
            for k, run in enumerate(runs, 1):
                rec = next((r for r in run["chats"] if r["id"] == chat["id"]), None)
                out = rec and next((o for o in rec["messages"] if o["id"] == m["id"]), None)
                if not out:
                    if rec and rec.get("error") and m["id"] in rec.get("asked", [m["id"]]):
                        cells.append("error")
                        total += 1
                        notes.append(f"### #{m['id']}, run {k}: not run\n\n{rec['error']}\n")
                    continue
                bad = score(m, out, [o for o in rec["messages"] if o["id"] < m["id"]], rec.get("start"))
                total += 1
                passed += not bad
                cells.append("FAIL" if bad else "pass")
                secs.append(out["seconds"])
                if bad:
                    notes.append(f"### #{m['id']}, run {k}: {'; '.join(bad)}\n\n> " + answer(out).replace("\n", "\n> ") + "\n")
            if cells:
                q = m["text"].split("\n")[0]
                rows.append(f"| {m['id']} | {q} | {m['want']} | {' '.join(cells)} | {round(sum(secs) / len(secs)) if secs else '-'} s |")
    head = [f"# Chat test set: {passed}/{total} passed", "", f"{len(runs)} run(s), {model}, {runs[0]['date']}, {runs[0]['server']}.", ""]
    for chat in cases["chats"]:
        for k, run in enumerate(runs, 1):
            rec = next((r for r in run["chats"] if r["id"] == chat["id"]), None)
            if rec and "start" in rec:
                got = rec["start"]["state"] if chat.get("cancel") else ", ".join(s["status"] for s in rec["start"]["statements"])
                if got != chat["expect_start"]:
                    head += [f"**Chat {chat['id']}, run {k}: the first job ended as {got}, not {chat['expect_start']}; its results do not count.**", ""]
    return "\n".join(head + ["| # | Message | Pass if | Result | Time |", "|---|---|---|---|---|"] + rows +
                     (["", "## Failures", ""] + notes if notes else [""])), passed, total


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("-s", "--server", default=os.environ.get("QUOD_URL", "http://127.0.0.1:8080"))
    ap.add_argument("-n", "--runs", type=int, default=1)
    ap.add_argument("-o", "--out", type=pathlib.Path)
    ap.add_argument("-m", "--model", default=MODEL)
    ap.add_argument("--only", help="message numbers, e.g. 5,13")
    ap.add_argument("--rescore", type=pathlib.Path, metavar="DIR")
    a = ap.parse_args()
    cases = json.loads((ROOT / "bench/chat/chat.json").read_text())
    out = a.rescore or a.out or ROOT / "docs/benchmarks" / (time.strftime("%Y-%m-%d") + "-chat")
    if a.rescore:
        runs = [json.loads(p.read_text()) for p in sorted(out.glob("run-*.json"))]
        if not runs:
            sys.exit(f"no run-*.json in {out}")
    else:
        keyfile = pathlib.Path.home() / ".config/quod/key"
        key = os.environ.get("QUOD_API_KEY") or (keyfile.read_text().strip() if keyfile.exists() else "")
        srv = Server(a.server, key, a.model)
        only = {int(x) for x in a.only.split(",")} if a.only else None
        out.mkdir(parents=True, exist_ok=True)
        if any(out.glob("run-*.json")):
            sys.exit(f"{out} already has results; choose another directory with -o")
        runs = []
        for n in range(1, a.runs + 1):
            t = time.time()
            say(f"run {n}/{a.runs}")
            # Three at a time: a key may have two jobs, and the chat shares one Lean worker.
            with cf.ThreadPoolExecutor(3) as ex:
                recs = [r for r in ex.map(lambda c: run_chat(srv, c, only), cases["chats"]) if r]
            run = {"date": time.strftime("%Y-%m-%d"), "server": a.server, "model": a.model, "seconds": round(time.time() - t), "chats": recs}
            (out / f"run-{n}.json").write_text(json.dumps(run, ensure_ascii=False, indent=1) + "\n")
            runs.append(run)
            say(f"run {n} took {run['seconds']} s")
    text, passed, total = report(cases, runs, runs[0]["model"])
    (out / "README.md").write_text(text + "\n")
    print(text)
    sys.exit(0 if passed == total else 1)


if __name__ == "__main__":
    main()
