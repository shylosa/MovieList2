"""Check startup writes by a copy of the old Windows EXE on a fixture DB."""

import argparse
import hashlib
import os
from pathlib import Path
import re
import shutil
import sqlite3
import subprocess
import tempfile
import time


EXPECTED_EXE = "b5a365e3a34345b6ed7a7e1fa74678b1fe1c2b3c3c0dd1f3412c4e80f422db2c"
ROOT = Path(__file__).resolve().parents[4]


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("exe", type=Path)
    exe = cli.parse_args().exe
    if hashlib.sha256(exe.read_bytes()).hexdigest() != EXPECTED_EXE:
        raise SystemExit("Expected the Stage 1.1 executable from OBSERVABILITY_IMPROVEMENT.md")
    schema_source = subprocess.check_output(
        ["git", "-C", str(ROOT), "show", "b90f48c:internal/storage/storage.go"], encoding="utf-8")
    schema = re.search(r"CREATE TABLE IF NOT EXISTS movies \([\s\S]*?\);", schema_source).group()
    work = Path(tempfile.mkdtemp(prefix="movielist-stage21-legacy-"))
    copy = Path(shutil.copyfile(exe, work / exe.name))
    db = work / "movies.db"
    hint = '{"tmdb_id":25405,"media_type":"movie","title":"Taking Chance","year":2009}'
    with sqlite3.connect(db) as conn:
        conn.execute(schema)
        conn.execute("ALTER TABLE movies ADD COLUMN localization_fingerprint TEXT NOT NULL DEFAULT ''")
        conn.execute("ALTER TABLE movies ADD COLUMN review_candidate TEXT DEFAULT NULL")
        for filename, identity, candidate in (
            ("First movie.mkv", 100, None),
            ("Second movie.mkv", 100, None),
            ("Zabiraja.Chjensa.2009.mkv", 0, hint),
        ):
            conn.execute('''INSERT INTO movies(filename, tmdb_id, title_ua, title_en, year,
                genres, "cast", plot, poster_url, local_poster_path, media_type, review_candidate)
                VALUES (?, ?, ?, ?, '2009', '', '', '', '', '', 'movie', ?)''',
                (filename, identity, filename, filename, candidate))

    env = dict(os.environ, DB_PATH="movies.db", TMDB_API_KEY="", GEMINI_API_KEY="",
               GROQ_API_KEY="", GROK_API_KEY="", MEDIA_FOLDER_PATH=str(work),
               WEBVIEW2_USER_DATA_FOLDER=str(work / "webview"))
    startup = subprocess.STARTUPINFO()
    startup.dwFlags |= subprocess.STARTF_USESHOWWINDOW
    startup.wShowWindow = 0
    print(f"Isolated executable and DB: {work}", flush=True)
    app = subprocess.Popen([copy], cwd=work, env=env, startupinfo=startup)
    try:
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            with sqlite3.connect(db, timeout=1) as conn:
                rows = conn.execute("SELECT tmdb_id, needs_review, review_reason, review_candidate "
                                    "FROM movies ORDER BY filename").fetchall()
            if rows == [(100, 1, "duplicate_tmdb_id", None), (100, 1, "duplicate_tmdb_id", None),
                        (0, 0, "", hint)]:
                print("Legacy EXE committed two startup review writes. Identity and the unresolved hint are intact.")
                return
            if app.poll() is not None:
                raise SystemExit(f"Legacy EXE exited {app.returncode} before the startup writes")
            time.sleep(.25)
        raise SystemExit("No startup writes observed before timeout")
    finally:
        if app.poll() is None:
            app.terminate()
            app.wait(timeout=5)


if __name__ == "__main__":
    main()
