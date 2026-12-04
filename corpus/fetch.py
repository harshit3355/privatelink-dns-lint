"""Freezes the benchmark corpus: public Terraform and Bicep code that declares
Azure private endpoints.

Search: GitHub code search for `azurerm_private_endpoint` (Terraform, .tf) and
`Microsoft.Network/privateEndpoints` (Bicep, .bicep). A query returns at most
1,000 hits, so each is split by `size:` range, and any range that still reports
more than 1,000 hits is halved until it fits. Hits are pinned by blob SHA and by
the commit SHA in their html_url; forks are skipped; identical blobs collapse.

A corpus unit is one directory at one commit: every .tf file (Terraform) or
every .bicep file (Bicep) in the directory that holds a hit, plus the files of
local modules it references (`source = "./x"` in .tf, `module m './x.bicep'` in
.bicep; relative paths only, up to 3 levels deep). Registry modules are not
fetched. Each repo also records its SPDX licence, archived flag and stars.
If more than 3,000 units are found, a uniform sample is kept: the 3,000 whose
sha256("repo|dir|kind|commit") is smallest. It is deterministic and has no bias by
name. search-totals.json records how many units were found and sampled.

    python corpus/fetch.py search     # writes manifest.jsonl, search-totals.json
    python corpus/fetch.py download   # fetches blobs into raw/<owner>__<repo>/<commit>/<path>

raw/ and cache/ are gitignored working data; the manifest is pointers only.
Needs an authenticated `gh` CLI. Only public data is read.
"""
import base64
import hashlib
import json
import posixpath
import re
import subprocess
import sys
import threading
import time
import urllib.parse
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
MANIFEST = HERE / "manifest.jsonl"
RAW = HERE / "raw"
CACHE = HERE / "cache"
MAX_UNITS = 3000
MAX_DEPTH = 3
QUERIES = [  # (kind, search text incl. extension)
    ("terraform", "azurerm_private_endpoint extension:tf"),
    ("bicep", "Microsoft.Network/privateEndpoints extension:bicep"),
]
EXT = {"terraform": ".tf", "bicep": ".bicep"}
START_RANGES = [(0, 1499), (1500, 2999), (3000, 5999), (6000, 11999), (12000, None)]
TF_SRC = re.compile(r'\bsource\s*=\s*"(\.{1,2}/[^"]*)"')
BICEP_MOD = re.compile(r"\bmodule\s+\w+\s+'(\.{1,2}/[^']+\.bicep)'")


def gh(*args, tries=8):
    for attempt in range(tries):
        out = subprocess.run(["gh", *args], capture_output=True, text=True, encoding="utf-8")
        if out.returncode == 0:
            return out.stdout
        err = out.stderr.strip()
        low = err.lower()
        if any(s in low for s in ("rate limit", "abuse", "secondary", "timeout", "tls", "eof",
                                  "connection", "http 502", "http 503", "http 504", "no such host")):
            print(f"  transient/rate limit, sleeping 60 s ({attempt + 1}/{tries}): {err[:80]}", file=sys.stderr)
            time.sleep(60)
            continue
        raise RuntimeError(err)
    raise RuntimeError("gave up after rate limits: " + " ".join(args)[:100])


def page(query, n):
    res = json.loads(gh("api", "-X", "GET", "search/code", "-f", f"q={query}",
                        "-f", "per_page=100", "-f", f"page={n}"))
    time.sleep(7)  # code search allows 10 requests a minute
    return res


def run_query(kind, text, lo, hi):
    """All hits of one size range; halves the range while it reports > 1,000 hits."""
    size = f"size:{lo}..{hi}" if hi is not None else f"size:>{lo - 1}"
    query = f"{text} {size}"
    cf = CACHE / "queries" / (hashlib.sha1(query.encode()).hexdigest() + ".json")
    if cf.exists():
        c = json.loads(cf.read_text(encoding="utf-8"))
        return c["hits"], c["totals"]
    res = page(query, 1)
    total = res.get("total_count", 0)
    print(f"{query!r}: total {total}", file=sys.stderr)
    if total > 1000 and (hi is None or hi > lo):
        mid = lo * 2 if hi is None else (lo + hi) // 2
        a, ta = run_query(kind, text, lo, mid)
        b, tb = run_query(kind, text, mid + 1, hi)
        hits, totals = a + b, {**ta, **tb}
    else:
        items, n = res.get("items", []), 1
        while len(res.get("items", [])) == 100 and n < 10:
            n += 1
            res = page(query, n)
            items += res.get("items", [])
        hits, totals = items, {query: total}
        print(f"  got {len(items)}", file=sys.stderr)
    cf.parent.mkdir(parents=True, exist_ok=True)
    cf.write_text(json.dumps({"hits": hits, "totals": totals}), encoding="utf-8")
    return hits, totals


_locks = {}


def lock(key):
    """One lock per cache file: threads sharing a repo must not write and read it at once."""
    return _locks.setdefault(key, threading.Lock())


def tree(repo, commit):
    """{dir: [(path, blob)]} of .tf / .bicep files at a commit (cached)."""
    cf = CACHE / "trees" / f"{repo.replace('/', '__')}__{commit}.json"
    with lock(cf):
        return _tree(repo, commit, cf)


def _tree(repo, commit, cf):
    if not cf.exists():
        res = json.loads(gh("api", f"repos/{repo}/git/trees/{commit}?recursive=1"))
        if res.get("truncated"):
            print(f"  tree truncated: {repo}@{commit[:8]}", file=sys.stderr)
        files = [[e["path"], e["sha"]] for e in res["tree"]
                 if e["type"] == "blob" and e["path"].endswith((".tf", ".bicep"))]
        cf.parent.mkdir(parents=True, exist_ok=True)
        tmp = cf.with_suffix(f".{time.monotonic_ns()}.tmp")
        tmp.write_text(json.dumps(files), encoding="utf-8")
        tmp.replace(cf)
    out = {}
    for path, sha in json.loads(cf.read_text(encoding="utf-8")):
        out.setdefault(posixpath.dirname(path), []).append((path, sha))
    return out


def blob_path(repo, commit, path):
    return RAW / repo.replace("/", "__") / commit / path


def fetch_blob(repo, commit, path, sha):
    """Bytes of the blob. raw.githubusercontent.com at the pinned commit is tried first
    (it does not use the API quota); the git blobs API is the fallback."""
    out = blob_path(repo, commit, path)
    with lock(out):
        return _fetch_blob(repo, commit, path, sha, out)


def _fetch_blob(repo, commit, path, sha, out):
    if out.exists():
        return out
    url = f"https://raw.githubusercontent.com/{repo}/{commit}/{urllib.parse.quote(path)}"
    try:
        with urllib.request.urlopen(url, timeout=30) as r:
            body = r.read()
    except Exception:
        data = json.loads(gh("api", f"repos/{repo}/git/blobs/{sha}"))
        body = base64.b64decode(data["content"])
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_bytes(body)
    return out


def repo_info(repo, cache):
    if repo not in cache:
        try:
            r = json.loads(gh("api", f"repos/{repo}"))
            cache[repo] = {"license": (r.get("license") or {}).get("spdx_id"),
                           "archived": r.get("archived", False), "stars": r.get("stargazers_count", 0)}
        except RuntimeError as e:
            print(f"  repo info failed {repo}: {str(e)[:100]}", file=sys.stderr)
            cache[repo] = {"license": None, "archived": None, "stars": None}
    return cache[repo]


def build_unit(repo, commit, d, kind):
    """Files of the directory plus local modules, as {path: blob}."""
    t, ext = tree(repo, commit), EXT[kind]
    files, seen_dirs = {}, set()

    def add_dir(dd, depth):
        if dd in seen_dirs:
            return
        seen_dirs.add(dd)
        for path, sha in t.get(dd, []):
            if path.endswith(ext):
                files[path] = sha
                if depth < MAX_DEPTH:
                    follow(path, sha, dd, depth)

    def add_file(path, depth):
        sha = dict(t.get(posixpath.dirname(path), [])).get(path)
        if sha and path not in files:
            files[path] = sha
            follow(path, sha, posixpath.dirname(path), depth)

    def follow(path, sha, dd, depth):
        try:
            text = fetch_blob(repo, commit, path, sha).read_text(encoding="utf-8", errors="replace")
        except (RuntimeError, OSError) as e:
            print(f"  blob failed {repo}/{path}: {str(e)[:100]}", file=sys.stderr)
            return
        pat = TF_SRC if kind == "terraform" else BICEP_MOD
        for ref in pat.findall(text):
            target = posixpath.normpath(posixpath.join(dd, ref))
            if target.startswith(".."):
                continue
            if kind == "terraform":
                add_dir("" if target == "." else target, depth + 1)
            else:
                add_file(target, depth + 1)

    add_dir(d, 0)
    return files


def cmd_search():
    totals, hits = {}, {}
    for kind, text in QUERIES:
        for lo, hi in START_RANGES:
            h, t = run_query(kind, text, lo, hi)
            totals.update(t)
            for x in h:
                if x["repository"].get("fork"):
                    continue
                m = re.search(r"/blob/([0-9a-f]{40})/", x["html_url"])
                if not m:
                    continue
                hits.setdefault(x["sha"], {"repo": x["repository"]["full_name"], "commit": m.group(1),
                                           "path": x["path"], "blob": x["sha"], "kind": kind})
    (HERE / "search-totals.json").write_text(json.dumps(totals, indent=1) + "\n", encoding="utf-8")
    per_kind = {k: sum(1 for h in hits.values() if h["kind"] == k) for k, _ in QUERIES}
    print(f"{len(hits)} distinct blobs {per_kind}, {len({h['repo'] for h in hits.values()})} repos", file=sys.stderr)

    # one unit per (repo, commit, dir, kind); a uniform, deterministic sample of them
    seeds = sorted({(h["repo"], posixpath.dirname(h["path"]), h["kind"], h["commit"]) for h in hits.values()},
                   key=lambda s: hashlib.sha256("|".join(s).encode()).hexdigest())
    found, seeds = len(seeds), seeds[:MAX_UNITS]
    totals["units found"], totals["units sampled"] = found, len(seeds)
    (HERE / "search-totals.json").write_text(json.dumps(totals, indent=1) + "\n", encoding="utf-8")
    print(f"{len(seeds)} of {found} units (cap {MAX_UNITS})", file=sys.stderr)
    rc_file = CACHE / "repos.json"
    rcache = json.loads(rc_file.read_text(encoding="utf-8")) if rc_file.exists() else {}
    def one(seed):
        repo, d, kind, commit = seed
        try:
            files = build_unit(repo, commit, d, kind)
        except (RuntimeError, OSError) as e:
            print(f"  unit failed {repo}@{commit[:8]}/{d}: {str(e)[:100]}", file=sys.stderr)
            return None
        if not files:
            return None
        info = repo_info(repo, rcache)
        return {"repo": repo, "commit": commit, "dir": d, "kind": kind,
                "files": [{"path": p, "blob": s} for p, s in sorted(files.items())],
                **info, "url": f"https://github.com/{repo}/tree/{commit}/{d}".rstrip("/")}

    units = []
    with ThreadPoolExecutor(8) as pool:  # blobs come from raw.githubusercontent.com, trees/repos from the API
        for i, u in enumerate(pool.map(one, seeds)):
            if u:
                units.append(u)
            if i % 100 == 0:
                print(f"  unit {i}/{len(seeds)}", file=sys.stderr)
    rc_file.write_text(json.dumps(rcache), encoding="utf-8")
    units.sort(key=lambda u: (u["repo"], u["dir"], u["kind"]))
    with MANIFEST.open("w", encoding="utf-8", newline="\n") as f:
        for u in units:
            f.write(json.dumps(u, sort_keys=True) + "\n")
    print(f"{len(units)} units written", file=sys.stderr)


def cmd_download():
    units = [json.loads(line) for line in MANIFEST.read_text(encoding="utf-8").splitlines()]
    todo = [(u["repo"], u["commit"], f["path"], f["blob"]) for u in units for f in u["files"]]
    failures = []
    for i, (repo, commit, path, sha) in enumerate(todo):
        if blob_path(repo, commit, path).exists():
            continue
        try:
            fetch_blob(repo, commit, path, sha)
        except (RuntimeError, OSError) as e:
            print(f"  {repo}/{path}: {str(e)[:120]}", file=sys.stderr)
            failures.append(f"{repo}\t{commit}\t{path}\t{str(e)[:120]}")
        if i % 200 == 0:
            print(f"  {i}/{len(todo)}", file=sys.stderr)
    (HERE / "download-failures.txt").write_text("\n".join(failures) + "\n", encoding="utf-8")
    print(f"{len(todo)} files, {len(failures)} failures", file=sys.stderr)


if __name__ == "__main__":
    {"search": cmd_search, "download": cmd_download}[sys.argv[1]]()
