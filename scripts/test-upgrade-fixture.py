#!/usr/bin/env python3
"""Build a legacy KoalaBye database fixture for upgrade tests.

Applies migrations/00001..<version>.sql the way goose does (recording each
version in goose_db_version), then optionally drops tables to mirror schema
drift seen in production (e.g. a v17 database without error_logs).

Usage: scripts/test-upgrade-fixture.py OUT_DB VERSION [DROP_TABLE ...]
"""
import glob
import os
import re
import sqlite3
import sys


def main() -> int:
    if len(sys.argv) < 3:
        print("usage: test-upgrade-fixture.py OUT_DB VERSION [DROP_TABLE ...]", file=sys.stderr)
        return 2
    out = sys.argv[1]
    target = int(sys.argv[2])
    drops = sys.argv[3:]
    if os.path.exists(out):
        os.remove(out)
    con = sqlite3.connect(out)
    con.execute(
        "CREATE TABLE goose_db_version ("
        "id INTEGER PRIMARY KEY AUTOINCREMENT, "
        "version_id INTEGER NOT NULL, "
        "is_applied INTEGER NOT NULL, "
        "tstamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP)"
    )
    con.execute("INSERT INTO goose_db_version(version_id,is_applied) VALUES(0,1)")
    applied = 0
    for path in sorted(glob.glob(os.path.join("migrations", "0*.sql"))):
        match = re.match(r"(\d+)_", os.path.basename(path))
        if not match:
            continue
        number = int(match.group(1))
        if number > target:
            break
        text = open(path, encoding="utf-8").read().replace("\r\n", "\n")
        if "-- +goose Up" not in text:
            continue
        up = text.split("-- +goose Up", 1)[1].split("-- +goose Down", 1)[0]
        up = re.sub(r"-- \+goose [^\n]*", "", up)
        con.executescript(up)
        con.execute("INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)", (number,))
        applied = number
    for table in drops:
        con.execute(f"DROP TABLE {table}")
    con.commit()
    con.close()
    print(f"fixture {out}: goose version {applied}, dropped {drops or 'none'}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
