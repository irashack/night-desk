#!/usr/bin/env python3
"""Refuse a migration whose number or name is taken, or older than the newest.

    check-migrations.py --target <ref> [--head <ref>] <dir> [<dir> ...]

Compares each migration directory (files named NNNN_description.sql) in
<head> (default HEAD) with the same directory in <target>, the tip of the
branch the change merges into. A migration in <head> that <target> lacks
fails when

  - <target> already has a migration with its number,
  - <target> already has a migration with its description, or
  - its number is lower than the newest migration on <target>,

because two branches that each took the next free number would otherwise
both merge, and a database migrated by one would skip or reorder the other.
It also fails when <head> itself has two migrations sharing a number.
Only git is needed; no checkout of <target>.
"""

import argparse
import re
import subprocess
import sys

NAME = re.compile(r"^(\d+)_(.+)\.sql$")


def listing(ref, directory):
    out = subprocess.run(
        ["git", "ls-tree", "--name-only", f"{ref}:{directory}"],
        capture_output=True, text=True,
    )
    if out.returncode != 0:
        return []  # the directory does not exist on that side yet
    return [n for n in out.stdout.splitlines() if n.endswith(".sql")]


def parse(names, directory, problems):
    parsed = {}
    for n in names:
        m = NAME.match(n)
        if not m:
            problems.append(f"{directory}/{n}: name must be NNNN_description.sql")
            continue
        parsed[n] = (int(m.group(1)), m.group(2))
    return parsed


def check(target, head, directory):
    problems = []
    theirs = parse(listing(target, directory), directory, [])
    ours = parse(listing(head, directory), directory, problems)

    by_number = {}
    for n, (num, _) in sorted(ours.items()):
        if num in by_number:
            problems.append(f"{directory}: {by_number[num]} and {n} share number {num}")
        by_number.setdefault(num, n)

    newest = max(theirs.items(), key=lambda kv: kv[1][0], default=None)
    taken_numbers = {num: n for n, (num, _) in theirs.items()}
    taken_names = {desc: n for n, (_, desc) in theirs.items()}
    width = len(NAME.match(newest[0]).group(1)) if newest else 4
    free = f"{(newest[1][0] if newest else 0) + 1:0{width}d}"
    for n, (num, desc) in sorted(ours.items()):
        if n in theirs:
            continue
        if num in taken_numbers:
            problems.append(f"{directory}/{n}: number {num} is already taken on the target by {taken_numbers[num]}")
        elif newest and num < newest[1][0]:
            problems.append(f"{directory}/{n}: number {num} is lower than the newest migration on the target, {newest[0]}")
        if desc in taken_names:
            problems.append(f"{directory}/{n}: name {desc!r} is already taken on the target by {taken_names[desc]}")
    return problems, free


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--target", required=True, help="the tip of the branch the change merges into")
    ap.add_argument("--head", default="HEAD", help="the change (default HEAD)")
    ap.add_argument("dirs", nargs="+", help="migration directories, relative to the repository root")
    args = ap.parse_args()

    failed = False
    for d in args.dirs:
        d = d.rstrip("/")
        problems, free = check(args.target, args.head, d)
        for p in problems:
            print(f"::error::{p}")
        if problems:
            failed = True
            print(f"{d}: rebase onto {args.target} and take the next free number, {free}.")
    if failed:
        sys.exit(1)
    print("Migrations: every new number is free and newer than the target's newest.")


if __name__ == "__main__":
    main()
