"""Per-attempt metadata, snapshots, and truthful migration of older analyses."""
import importlib.metadata
import json
import os
import platform
import uuid
from . import store
from .config import DATA, MODEL, WHISPER


def sizes(folder):
    raw = derived = count = 0
    for path in folder.rglob('*'):
        relative = path.relative_to(folder)
        if relative.parts[0] == 'runs' or path.is_symlink() or not path.is_file():
            continue
        try:
            size = path.stat().st_size
        except FileNotFoundError:
            continue
        count += 1
        if relative.parts[0] == 'raw':
            raw += size
        else:
            derived += size
    return {'raw_bytes': raw, 'derived_bytes': derived, 'total_bytes': raw + derived,
            'file_count': count, 'scope': 'video-workspace-excluding-run-history'}


def versions():
    result = {'python': platform.python_version(), 'platform': platform.platform(), 'machine': platform.machine()}
    for package in ('mlx-lm', 'mlx-whisper', 'yt-dlp', 'opencc-python-reimplemented'):
        try:
            result[package] = importlib.metadata.version(package)
        except importlib.metadata.PackageNotFoundError:
            pass
    return result


def begin(video_id, prompt_version):
    run_id = uuid.uuid4().hex
    folder = DATA / 'videos' / video_id
    cache = {'source': (folder / 'raw/source.mp4').exists(),
             'transcript': (folder / 'transcript.json').exists(),
             'analysis_chunks_before': len(list((folder / 'analysis-chunks').glob('*.json')))}
    with store.db() as c:
        c.execute('''INSERT INTO analysis_runs(id,video_id,started_at,status,model,asr_model,
                     prompt_version,versions,cache,pid) VALUES(?,?,?,'running',?,?,?,?,?,?)''',
                  (run_id, video_id, store.now(), str(MODEL), str(WHISPER), prompt_version,
                   json.dumps(versions()), json.dumps(cache), os.getpid()))
    return run_id


def finish(run_id, status, elapsed, stages, error=None):
    from .files import write_json
    with store.db() as c:
        row = c.execute('SELECT video_id FROM analysis_runs WHERE id=?', (run_id,)).fetchone()
        folder = DATA / 'videos' / row['video_id']
        c.execute('''UPDATE analysis_runs SET finished_at=?,elapsed_seconds=?,status=?,stages=?,sizes=?,error=?
                     WHERE id=?''', (store.now(), elapsed, status, json.dumps(stages), json.dumps(sizes(folder)), error, run_id))
    record = next(r for r in store.runs(row['video_id']) if r['id'] == run_id)
    directory = folder / 'runs' / run_id
    if status == 'complete' and (folder / 'analysis.json').exists():
        write_json(directory / 'analysis.json', json.loads((folder / 'analysis.json').read_text()))
    write_json(directory / 'record.json', record)
    return record


def recover_interrupted(pid=None):
    """Caller must own pipeline.lock. Detection time is not a fabricated end time."""
    for record in store.runs():
        if not record.get('job_id') and record['status'] == 'running' and (pid is None or record['pid'] == pid):
            finish(record['id'], 'interrupted', None, record['stages'],
                   '偵測到前次程序中斷；實際結束時間與耗時未知，finished_at 為偵測時間')


def import_legacy():
    from .files import write_json
    with store.db() as c:
        pending = c.execute('''SELECT v.id,v.analysis FROM videos v WHERE v.status='complete'
             AND NOT EXISTS(SELECT 1 FROM analysis_runs r WHERE r.video_id=v.id)''').fetchall()
    for row in pending:
        folder = DATA / 'videos' / row['id']
        analysis = json.loads(row['analysis'])
        provenance = analysis.get('provenance', {})
        transcript_file = folder / 'transcript.json'
        transcript = json.loads(transcript_file.read_text()) if transcript_file.exists() else {}
        run_id = 'legacy-' + row['id']
        with store.db() as c:
            c.execute('''INSERT OR IGNORE INTO analysis_runs(id,video_id,finished_at,status,model,asr_model,
                         prompt_version,sizes,versions,legacy) VALUES(?,?,?,'complete',?,?,?,?,?,1)''',
                      (run_id, row['id'], provenance.get('generated_at'), provenance.get('model'),
                       transcript.get('model'), provenance.get('prompt_version'), json.dumps(sizes(folder)),
                       json.dumps({'mlx-lm': provenance.get('engine_version')})))
        record = next(r for r in store.runs(row['id']) if r['id'] == run_id)
        write_json(folder / 'runs' / run_id / 'record.json', record)
