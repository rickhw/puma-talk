"""Exercise the unchanged Python Agent against a real Go HTTP server, without GPU inference."""
import hashlib
import json
import os
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import httpx

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'worker'))
from app import worker  # noqa: E402


def main():
    with tempfile.TemporaryDirectory(prefix='puma-protocol-') as temporary:
        folder = Path(temporary)
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        origin = f'http://127.0.0.1:{port}'
        env = {**os.environ, 'PUBLIC_URL': origin, 'WRITE_EMAILS': 'admin@example.org',
               'GOCACHE': str(ROOT / '.cache/go-build')}
        with (folder / 'server.log').open('w') as log:
            binary = folder / 'puma-server'
            subprocess.run(['go', 'build', '-o', str(binary), './cmd/puma-server'], cwd=ROOT, env=env, check=True)
            proc = subprocess.Popen([str(binary), '--addr', f'127.0.0.1:{port}', '--data', str(folder / 'state')],
                                    cwd=ROOT, env=env, stdout=log, stderr=log)
            try:
                with httpx.Client(base_url=origin, timeout=10) as client:
                    for _ in range(100):
                        try:
                            if client.get('/api/health').status_code == 200:
                                break
                        except httpx.HTTPError:
                            pass
                        time.sleep(0.1)
                    else:
                        raise RuntimeError('Go server did not start')
                    session = secrets.token_hex(32)
                    with sqlite3.connect(folder / 'state/library.sqlite3') as db:
                        db.execute('INSERT INTO sessions VALUES(?,?,?,?)',
                                   (hashlib.sha256(session.encode()).hexdigest(), 'admin@example.org', 'test-csrf', '2099-01-01T00:00:00Z'))
                    client.cookies.set('puma_session', session)
                    client.headers.update({'Origin': origin, 'X-CSRF-Token': 'test-csrf'})
                    registered = client.post('/api/nodes', json={'name': 'protocol fixture'})
                    registered.raise_for_status()
                    enrollment = registered.json()
                    enrolled = client.post('/api/worker/enroll', json=enrollment)
                    enrolled.raise_for_status()
                    token = enrolled.json()['token']
                    # Only readiness is substituted: HTTP, leases, uploads, downloads and hashes are the original Agent methods.
                    worker.readiness = lambda _: {'ready': True, 'system': 'Darwin', 'machine': 'arm64',
                                                   'model': 'fixture-model', 'asr_model': 'fixture-whisper'}
                    agent = worker.Agent({'server_url': origin, 'token': token, 'cache': str(folder / 'cache')})
                    agent.heartbeat()
                    assert agent.sync_models() is True
                    queued = client.post('/api/videos', json={'url': 'https://youtu.be/4dIMaWvxlug'})
                    queued.raise_for_status()
                    job = agent.request('POST', '/api/worker/claim').json()
                    agent.current = job
                    source = folder / 'files'
                    source.mkdir()
                    text = source / 'transcript.txt'
                    text.write_text('原節點協定驗證：不是模型推論結果。')
                    agent.upload(text, source)
                    manifest = {'path': 'transcript.txt', 'bytes': text.stat().st_size,
                                'sha256': hashlib.sha256(text.read_bytes()).hexdigest()}
                    target = folder / 'download'
                    target.mkdir()
                    agent.download(manifest, target)
                    assert (target / 'transcript.txt').read_bytes() == text.read_bytes()
                    agent.heartbeat()
                    agent.request('POST', f"/api/worker/jobs/{job['job_id']}/fail", headers=agent.lease_headers(),
                                  json={'elapsed_seconds': 0, 'error': 'fixture failure; no inference performed'})
                    agent.current = None
                    retry = client.post('/api/videos/4dIMaWvxlug/retry')
                    retry.raise_for_status()
                    retry_job = agent.request('POST', '/api/worker/claim').json()
                    assert retry_job['inputs'][0]['sha256'] == manifest['sha256']
                    agent.current = retry_job
                    revoked = client.post(f"/api/nodes/{enrollment['node_id']}/enrollment")
                    revoked.raise_for_status()
                    try:
                        agent.heartbeat()
                    except httpx.HTTPStatusError as error:
                        assert error.response.status_code == 401
                    else:
                        raise AssertionError('revoked worker credential remained active')
                    print('Python Agent ↔ Go: enrollment, heartbeat, configuration, claim, upload, download, retry, checkpoint and revocation passed (no GPU inference).')
            finally:
                proc.terminate()
                proc.wait(timeout=20)


if __name__ == '__main__':
    main()
