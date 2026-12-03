import json
import sqlite3
from contextlib import contextmanager
from contextlib import nullcontext
from datetime import datetime, timezone
from .config import DATA


def now():
    return datetime.now(timezone.utc).isoformat()


@contextmanager
def db():
    conn = sqlite3.connect(DATA / 'library.sqlite3', timeout=30)
    conn.row_factory = sqlite3.Row
    conn.execute('PRAGMA foreign_keys=ON')
    try:
        yield conn
        conn.commit()
    finally:
        conn.close()


def init():
    with db() as c:
        c.execute('PRAGMA journal_mode=WAL')
        c.executescript('''
        CREATE TABLE IF NOT EXISTS videos (
            id TEXT PRIMARY KEY, title TEXT NOT NULL, channel TEXT DEFAULT '',
            duration REAL DEFAULT 0, published TEXT DEFAULT '', status TEXT DEFAULT 'queued',
            stage TEXT DEFAULT '等待分析', progress INTEGER DEFAULT 0, error TEXT,
            created TEXT NOT NULL, updated TEXT NOT NULL, analysis TEXT);
        CREATE TABLE IF NOT EXISTS terms (
            key TEXT PRIMARY KEY, name_zh TEXT NOT NULL, name_en TEXT NOT NULL,
            abbreviation TEXT, aliases TEXT NOT NULL, related TEXT NOT NULL,
            definition TEXT NOT NULL, category TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS mentions (
            term_key TEXT REFERENCES terms(key), video_id TEXT REFERENCES videos(id),
            start REAL NOT NULL, quote TEXT NOT NULL,
            PRIMARY KEY(term_key, video_id, start));
        CREATE TABLE IF NOT EXISTS channels (
            id INTEGER PRIMARY KEY AUTOINCREMENT, url TEXT NOT NULL UNIQUE,
            name TEXT NOT NULL, timezone TEXT NOT NULL, times TEXT NOT NULL,
            weekdays TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
            lookback_days INTEGER NOT NULL DEFAULT 7, scan_limit INTEGER NOT NULL DEFAULT 20,
            next_scan TEXT NOT NULL, last_scan TEXT, last_error TEXT,
            created TEXT NOT NULL, updated TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS channel_videos (
            channel_id INTEGER REFERENCES channels(id) ON DELETE CASCADE,
            video_id TEXT REFERENCES videos(id), discovered TEXT NOT NULL,
            PRIMARY KEY(channel_id,video_id));
        CREATE TABLE IF NOT EXISTS channel_scans (
            id TEXT PRIMARY KEY, channel_id INTEGER REFERENCES channels(id) ON DELETE SET NULL,
            started_at TEXT NOT NULL, finished_at TEXT, status TEXT NOT NULL,
            discovered INTEGER NOT NULL DEFAULT 0, queued INTEGER NOT NULL DEFAULT 0,
            error TEXT, snapshot TEXT);
        CREATE TABLE IF NOT EXISTS analysis_runs (
            id TEXT PRIMARY KEY, video_id TEXT NOT NULL REFERENCES videos(id),
            started_at TEXT, finished_at TEXT, elapsed_seconds REAL, status TEXT NOT NULL,
            model TEXT, asr_model TEXT, prompt_version TEXT, error TEXT,
            stages TEXT NOT NULL DEFAULT '{}', sizes TEXT NOT NULL DEFAULT '{}',
            versions TEXT NOT NULL DEFAULT '{}', cache TEXT NOT NULL DEFAULT '{}',
            legacy INTEGER NOT NULL DEFAULT 0, pid INTEGER);
        CREATE INDEX IF NOT EXISTS analysis_runs_video ON analysis_runs(video_id,finished_at);
        CREATE INDEX IF NOT EXISTS channels_due ON channels(enabled,next_scan);
        CREATE TABLE IF NOT EXISTS web_sessions (
            token_hash TEXT PRIMARY KEY, subject TEXT NOT NULL, email TEXT NOT NULL,
            csrf_token TEXT NOT NULL, created_at TEXT NOT NULL, expires_at TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS nodes (
            id TEXT PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
            token_hash TEXT UNIQUE, enrollment_hash TEXT UNIQUE, enrollment_expires TEXT,
            created_at TEXT NOT NULL, enrolled_at TEXT, last_seen TEXT,
            capabilities TEXT NOT NULL DEFAULT '{}', deleted_at TEXT);
        CREATE TABLE IF NOT EXISTS node_jobs (
            id TEXT PRIMARY KEY, video_id TEXT NOT NULL REFERENCES videos(id),
            node_id TEXT NOT NULL REFERENCES nodes(id), run_id TEXT NOT NULL REFERENCES analysis_runs(id),
            status TEXT NOT NULL, lease_hash TEXT NOT NULL, lease_expires TEXT NOT NULL,
            created_at TEXT NOT NULL, finished_at TEXT, error TEXT);
        CREATE UNIQUE INDEX IF NOT EXISTS one_job_per_video ON node_jobs(video_id) WHERE status='running';
        CREATE UNIQUE INDEX IF NOT EXISTS one_job_per_node ON node_jobs(node_id) WHERE status='running';
        CREATE TABLE IF NOT EXISTS job_artifacts (
            job_id TEXT NOT NULL REFERENCES node_jobs(id), path TEXT NOT NULL, bytes INTEGER NOT NULL,
            sha256 TEXT NOT NULL, PRIMARY KEY(job_id,path));
        CREATE TABLE IF NOT EXISTS node_model_commands (
            id TEXT PRIMARY KEY, node_id TEXT NOT NULL REFERENCES nodes(id), version INTEGER NOT NULL,
            configuration TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
            requested_at TEXT NOT NULL, requested_by TEXT NOT NULL, updated_at TEXT NOT NULL,
            detail TEXT NOT NULL DEFAULT '', UNIQUE(node_id,version));
        ''')
        existing = {row['name'] for row in c.execute('PRAGMA table_info(analysis_runs)')}
        for name, kind in {'node_id':'TEXT','job_id':'TEXT','worker_elapsed_seconds':'REAL'}.items():
            if name not in existing:
                c.execute(f'ALTER TABLE analysis_runs ADD COLUMN {name} {kind}')
        existing={row['name'] for row in c.execute('PRAGMA table_info(nodes)')}
        for name in ('desired_model_version','applied_model_version'):
            if name not in existing:
                c.execute(f'ALTER TABLE nodes ADD COLUMN {name} INTEGER NOT NULL DEFAULT 0')


def add(video_id):
    with db() as c:
        c.execute('INSERT OR IGNORE INTO videos(id,title,created,updated) VALUES(?,?,?,?)',
                  (video_id, video_id, now(), now()))


def update(video_id, **fields):
    allowed = {'title', 'channel', 'duration', 'published', 'status', 'stage', 'progress', 'error', 'analysis'}
    if not fields.keys() <= allowed:
        raise ValueError('Invalid fields')
    fields['updated'] = now()
    with db() as c:
        c.execute('UPDATE videos SET ' + ','.join(f'{k}=?' for k in fields) + ' WHERE id=?',
                  (*fields.values(), video_id))


def video(video_id):
    with db() as c:
        row = c.execute('SELECT * FROM videos WHERE id=?', (video_id,)).fetchone()
    if row is None:
        return None
    result = dict(row)
    result['analysis'] = json.loads(result['analysis']) if result['analysis'] else None
    return result


def videos():
    with db() as c:
        return [dict(r) for r in c.execute('SELECT id,title,channel,duration,published,status,stage,progress,error,updated FROM videos ORDER BY published DESC,created DESC')]


def save_analysis(video_id, analysis, connection=None):
    # Replace this video's index atomically; retain definitions from other videos.
    with nullcontext(connection) if connection is not None else db() as c:
        existing = [dict(r) for r in c.execute('SELECT * FROM terms ORDER BY rowid')]
        by_zh, by_en = {}, {}
        existing_by_key = {r['key']: r for r in existing}
        for row in existing:
            by_zh.setdefault(row['name_zh'].strip().casefold(), row['key'])
            if row['name_en'].strip():
                by_en.setdefault(row['name_en'].strip().casefold(), row['key'])
        normalized = {}
        for term in analysis['terms']:
            zh, en = term['name_zh'].strip().casefold(), term['name_en'].strip().casefold()
            key = by_zh.get(zh) or by_en.get(en) or term['key']
            term['key'] = key
            by_zh.setdefault(zh, key)
            if en:
                by_en.setdefault(en, key)
            if key in normalized:
                first = normalized[key]
                first['evidence'].extend(term['evidence'])
                first['aliases'] = list(dict.fromkeys(first['aliases'] + term['aliases'] +
                                        [n for n in (term['name_zh'], term['name_en']) if n and n not in (first['name_zh'], first['name_en'])]))
                first['related'] = list(dict.fromkeys(first['related'] + term['related']))
            else:
                normalized[key] = term
        analysis['terms'] = list(normalized.values())
        c.execute('DELETE FROM mentions WHERE video_id=?', (video_id,))
        for term in analysis['terms']:
            previous = existing_by_key.get(term['key'])
            if previous:
                alternatives = [n for n in (term['name_zh'], term['name_en'])
                                if n and n not in (previous['name_zh'], previous['name_en'])]
                aliases = list(dict.fromkeys(json.loads(previous['aliases']) + term['aliases'] + alternatives))
                related = list(dict.fromkeys(json.loads(previous['related']) + term['related']))
                c.execute('UPDATE terms SET aliases=?,related=? WHERE key=?',
                          (json.dumps(aliases, ensure_ascii=False), json.dumps(related, ensure_ascii=False), term['key']))
            c.execute('INSERT OR IGNORE INTO terms VALUES(?,?,?,?,?,?,?,?)',
                      (term['key'], term['name_zh'], term['name_en'], term['abbreviation'],
                       json.dumps(term['aliases'], ensure_ascii=False), json.dumps(term['related'], ensure_ascii=False),
                       term['definition'], term['category']))
            for evidence in term['evidence']:
                c.execute('INSERT OR IGNORE INTO mentions VALUES(?,?,?,?)',
                          (term['key'], video_id, evidence['start'], evidence['quote']))
        c.execute('DELETE FROM terms WHERE key NOT IN (SELECT term_key FROM mentions)')
        c.execute("UPDATE videos SET analysis=?,status='complete',stage='分析完成',progress=100,error=NULL,updated=? WHERE id=?",
                  (json.dumps(analysis, ensure_ascii=False), now(), video_id))


def terms():
    with db() as c:
        result = []
        for row in c.execute('SELECT * FROM terms ORDER BY name_zh'):
            term = dict(row)
            for field in ('aliases', 'related'):
                term[field] = json.loads(term[field])
            term['mentions'] = [dict(r) for r in c.execute('''SELECT m.video_id,m.start,m.quote,v.title
                FROM mentions m JOIN videos v ON v.id=m.video_id WHERE term_key=? ORDER BY v.published DESC,m.start''', (term['key'],))]
            result.append(term)
        return result


def runs(video_id=None, connection=None):
    with nullcontext(connection) if connection is not None else db() as c:
        query = 'SELECT r.*,v.title,n.name node_name FROM analysis_runs r JOIN videos v ON v.id=r.video_id LEFT JOIN nodes n ON n.id=r.node_id'
        rows = c.execute(query + (' WHERE video_id=?' if video_id else '') +
                         ' ORDER BY COALESCE(r.started_at,r.finished_at) DESC,r.id DESC',
                         (video_id,) if video_id else ()).fetchall()
    result = []
    for row in rows:
        item = dict(row)
        for key in ('stages', 'sizes', 'versions', 'cache'):
            item[key] = json.loads(item[key])
        item['legacy'] = bool(item['legacy'])
        result.append(item)
    return result
