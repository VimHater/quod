#!/usr/bin/env python3
"""Run problems with and without a research feature side by side (both jobs of a pair at
the same time), on a server with two job slots.

  compare.py -s URL [-w web|research|both|repair] [--only] [-n ROUNDS] [-m MINUTES] [-o results.json] PROBLEM...

The access key is read from $QUOD_API_KEY or ~/.config/quod/key.
"""
import argparse, concurrent.futures as cf, datetime as dt, json, os, pathlib, threading, time, urllib.error, urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[3]
MODEL = "9router:cx/gpt-6.2-sol"
ap = argparse.ArgumentParser()
ap.add_argument("-s", required=True); ap.add_argument("-w", choices=["web", "research", "both", "repair"], default="web")
ap.add_argument("-n", type=int, default=2)
ap.add_argument("--only", action="store_true", help="skip the baseline side; one job at a time")
ap.add_argument("-m", type=float, default=10); ap.add_argument("-o", default="results.json"); ap.add_argument("problems", nargs="+")
a = ap.parse_args()
key = os.environ.get("QUOD_API_KEY") or (pathlib.Path.home() / ".config/quod/key").read_text().strip()


def call(method, path, body=None):
    for attempt in range(40):
        req = urllib.request.Request(a.s + path, method=method, data=json.dumps(body).encode() if body else None,
                                     headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                t = r.read()
                return json.loads(t) if t else None
        except urllib.error.HTTPError as e:
            if e.code not in (429, 503):
                raise RuntimeError(f"{method} {path}: {e.code} {e.read()[:200]}")
        except OSError:
            if method == "POST" and path == "/v1/jobs":
                raise
        time.sleep(5)
    raise RuntimeError("server stayed busy")


def events(jid):
    req = urllib.request.Request(f"{a.s}/v1/jobs/{jid}/events", headers={"Authorization": "Bearer " + key})
    out = []
    with urllib.request.urlopen(req, timeout=60) as r:
        for line in r:
            if line.startswith(b"data: "):
                out.append(json.loads(line[6:]))
            if line.startswith(b"event: end"):
                break
    return out


def at(e):
    return dt.datetime.fromisoformat(e["time"].replace("Z", "+00:00"))


running = {}  # job label -> its view, for the status line


def say(*parts):
    print(time.strftime("%H:%M:%S"), *parts, flush=True)


def status():
    while True:
        time.sleep(60)
        for label, (started, v) in sorted(running.items()):
            s = (v.get("statements") or [{}])[0]
            f = s.get("research") or {}
            say(f"  ... {label}: {v['state']}, {round(time.time() - started) if started else 0}s, {len(s.get('attempts') or [])} attempts"
                + (f", web: {f['web'].get('found') or f['web'].get('error') or 'nothing'}" if f.get("web") else ""))


threading.Thread(target=status, daemon=True).start()


def run(problem, rnd, research):
    label = f"{problem} round {rnd} {a.w if research else 'baseline'}"
    try:
        return run1(problem, rnd, research, label)
    finally:
        running.pop(label, None)


def run1(problem, rnd, research, label):
    code = (ROOT / f"bench/problems_in_lean/{problem}.lean").read_text()
    code = code[code.index("theorem"):]
    jid = call("POST", "/v1/jobs", {"input": code, "options": {"prover_model": MODEL, "aux_model": MODEL, "no_explain": True, **{k: True for k in ("web", "research") if research and a.w in (k, "both")},
        **({"no_repair": True} if a.w == "repair" and not research else {})}})["id"]
    say(f"started {label} (job {jid})")
    t0, started = time.time(), None
    while True:
        v = call("GET", "/v1/jobs/" + jid)
        if v["state"] in ("done", "failed", "canceled"):
            break
        if v["state"] != "queued" and started is None:
            started = time.time()
        running[label] = (started if started != float("inf") else None, v)
        if started and time.time() - started > a.m * 60:
            call("POST", f"/v1/jobs/{jid}/cancel")
            started = float("inf")
        time.sleep(3)
    evs = [e for e in events(jid) if e.get("time")]
    s = (v.get("statements") or [{}])[0]
    start = next((at(e) for e in evs if e["type"] == "stage"), None)
    end = next((at(e) for e in evs if e["type"] in ("proved", "disproved")), None)
    win = next((x for x in s.get("attempts", []) if x["verified"] and x["stage"] != "outline" and not x["stage"].startswith(("repair:", "step:"))), {})
    r = {"problem": problem, "round": rnd, "research": a.w if research else None, "status": s.get("status"), "state": v["state"], "job": jid,
         "seconds": round((end - start).total_seconds()) if start and end else None,
         "by": f"{win.get('stage')} {win.get('session')}.{win.get('n')}" if win else None, "informed": bool(win.get("informed")),
         "attempts": len(s.get("attempts", [])), "informed_attempts": sum(bool(x.get("informed")) for x in s.get("attempts", [])),
         "found": s.get("research"),
         "notes_at": next((round((at(e) - start).total_seconds()) for e in evs if start and e["type"] == "research" and "found" in e.get("message", "")), None),
         "proof": s.get("proof")}
    f = r["found"] or {}
    used = [l["name"] for l in f.get("lemmas") or [] if l.get("in_proof")]
    web = f.get("web") or {}
    say(f"{label}: "
          f"{r['status'] if end else 'NOT PROVED'} {r['seconds'] or '-'}s by {r['by']}{' (had notes)' if r['informed'] else ''}, "
          f"{r['attempts']} attempts ({r['informed_attempts']} with notes); notes at {r['notes_at']}s, "
          f"{len(f.get('lemmas') or [])} lemmas, used {used}, web {web.get('found') or web.get('error', '-')[:80]} {' '.join(web.get('sources') or [])}")
    return r


out = []
for rnd in range(1, a.n + 1):
    for p in a.problems:
        if a.only:
            try:
                out.append(run(p, rnd, True))
            except Exception as e:
                print("ERROR", p, rnd, e, flush=True)
            pathlib.Path(a.o).write_text(json.dumps(out, indent=1, ensure_ascii=False))
            continue
        with cf.ThreadPoolExecutor(2) as ex:
            first = rnd % 2 == 1
            fs = [ex.submit(run, p, rnd, first)]
            time.sleep(1)
            fs.append(ex.submit(run, p, rnd, not first))
            for f in fs:
                try:
                    out.append(f.result())
                except Exception as e:
                    print("ERROR", p, rnd, e, flush=True)
        pathlib.Path(a.o).write_text(json.dumps(out, indent=1, ensure_ascii=False))
print("finished", flush=True)
