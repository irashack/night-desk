#!/usr/bin/env python3
"""After a push to the default branch, fail open pull requests whose migrations it took.

    migrations-stale-prs.py <branch> <dir> [<dir> ...]

A pull request's own check compared it with the branch as it was when the
pull request last ran. When the branch since gained a migration with the
same number (another pull request merged first), the old green check would
let the second one merge. This runs check-migrations.py for every open pull
request into <branch> against the branch's new tip (HEAD here) and, for each
that now fails, posts a failing "migrations / check (pull_request)" status
on its head commit (MIGRATIONS_CONTEXT overrides the name), which holds the
merge until it is rebased, and comments once to say why.

Works on GitHub Actions and compatible forges: needs GITHUB_TOKEN, GITHUB_SERVER_URL,
GITHUB_REPOSITORY and the run's GITHUB_RUN_ID (GITHUB_RUN_NUMBER elsewhere)
(GitHub), as both set them, and the repository fetched into the current
directory with an authenticated origin.
"""

import json
import os
import subprocess
import sys
import urllib.request

CONTEXT = os.environ.get("MIGRATIONS_CONTEXT", "migrations / check (pull_request)")
here = os.path.dirname(os.path.abspath(__file__))
server, repo = os.environ["GITHUB_SERVER_URL"], os.environ["GITHUB_REPOSITORY"]
github = server == "https://github.com"
api = f"https://api.github.com/repos/{repo}" if github else f"{server}/api/v1/repos/{repo}"
run = os.environ.get("GITHUB_RUN_ID" if github else "GITHUB_RUN_NUMBER", "")
run_url = f"{server}/{repo}/actions/runs/{run}"


def call(method, path, body=None):
    req = urllib.request.Request(
        api + path, method=method,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Authorization": f"token {os.environ['GITHUB_TOKEN']}", "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)


def open_pulls(branch):
    page, out = 1, []
    while True:
        batch = call("GET", f"/pulls?state=open&limit=50&per_page=50&page={page}")
        out += [p for p in batch if p["base"]["ref"] == branch]
        if len(batch) < 50:
            return out
        page += 1


def main():
    branch, dirs = sys.argv[1], sys.argv[2:]
    tip = subprocess.run(["git", "rev-parse", "HEAD"], capture_output=True, text=True, check=True).stdout.strip()
    stale = 0
    for pr in open_pulls(branch):
        sha = pr["head"]["sha"]
        # The pull request ref, which also reaches a fork's commits.
        if subprocess.run(["git", "fetch", "-q", "--depth", "1", "origin", f"refs/pull/{pr['number']}/head"]).returncode != 0:
            print(f"#{pr['number']}: could not fetch {sha}; skipped")
            continue
        res = subprocess.run(
            [sys.executable, os.path.join(here, "check-migrations.py"), "--target", tip, "--head", sha, *dirs],
            capture_output=True, text=True,
        )
        if res.returncode == 0:
            continue
        stale += 1
        report = res.stdout.replace("::error::", "").replace(f"rebase onto {tip}", f"rebase onto {branch}").strip()
        print(f"#{pr['number']} ({sha[:10]}):\n{report}")
        statuses = call("GET", f"/commits/{sha}/statuses?limit=50&per_page=100")
        if any(s.get("context") == CONTEXT and s.get("status", s.get("state")) == "failure"
               and "since merged" in (s.get("description") or "") for s in statuses):
            continue  # already marked on an earlier push
        call("POST", f"/statuses/{sha}", {
            "state": "failure",
            "context": CONTEXT,
            "description": f"{branch} since merged a migration this one collides with: rebase and take the next free number",
            "target_url": run_url,
        })
        call("POST", f"/issues/{pr['number']}/comments", {
            "body": f"{branch} gained a migration (at {tip[:10]}) that this pull request's migration collides with, "
                    f"so its migrations check now fails:\n\n```\n{report}\n```\n",
        })
    print(f"{stale} open pull request(s) now collide with {branch}." if stale else f"No open pull request collides with {branch}.")


if __name__ == "__main__":
    main()
