#!/usr/bin/env python3
"""Register a separate PUMA Mac node; never reuse another site's credentials."""
import argparse
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import urllib.request
from pathlib import Path
from urllib.parse import urlparse


def origin(value):
    u = urlparse(value)
    if (u.scheme not in ('https', 'http') or not u.hostname or u.username or u.password
            or u.path not in ('', '/') or u.query or u.fragment
            or u.scheme != 'https' and u.hostname not in ('127.0.0.1', 'localhost', '::1')):
        raise ValueError('server 必須是 HTTPS origin；HTTP 僅限本機')
    return value.rstrip('/')


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        raise ValueError('節點註冊不允許重新導向')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--server', required=True)
    p.add_argument('--node', required=True)
    p.add_argument('--code', required=True)
    p.add_argument('--model', type=Path, required=True)
    p.add_argument('--whisper', type=Path, required=True)
    p.add_argument('--directory', type=Path, default=Path('.node/puma'))
    args = p.parse_args()
    server = origin(args.server)
    if sys.platform != 'darwin' or os.uname().machine != 'arm64':
        p.error('分析節點需要 Apple Silicon macOS')
    if not shutil.which('ffmpeg'):
        p.error('請先安裝 FFmpeg')
    for model in (args.model, args.whisper):
        if not model.expanduser().is_dir():
            p.error(f'模型路徑不存在：{model}')
    directory = args.directory.expanduser().resolve()
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    credentials = directory / 'agent.credentials.json'
    if credentials.exists():
        p.error('此目錄已有節點憑證；重新註冊請使用新的目錄，避免覆蓋執行中的節點')
    opener = urllib.request.build_opener(NoRedirect)
    body = json.dumps({'node_id': args.node, 'code': args.code}).encode()
    req = urllib.request.Request(server + '/api/worker/enroll', data=body,
                                 headers={'Content-Type': 'application/json'})
    with opener.open(req, timeout=30) as response:
        enrolled = json.load(response)
    configuration = {'server_url': server, 'node_id': enrolled['node_id'], 'token': enrolled['token'],
                     'model': str(args.model.expanduser().resolve()),
                     'whisper': str(args.whisper.expanduser().resolve()),
                     'models_dir': str(directory / 'models'), 'cache': str(directory / 'cache')}
    # Persist immediately after enrollment so package/network failures do not lose the credential.
    fd = os.open(credentials, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as out:
        json.dump(configuration, out, ensure_ascii=False, indent=2)
    req = urllib.request.Request(server + '/api/worker/package', headers={'Authorization': 'Bearer ' + enrolled['token']})
    with opener.open(req, timeout=60) as response:
        package = response.read(4 * 1024 * 1024 + 1)
    if len(package) > 4 * 1024 * 1024:
        raise ValueError('worker 套件超過限制')
    with tarfile.open(fileobj=io.BytesIO(package), mode='r:gz') as archive:
        members = archive.getmembers()
        if any(not m.isfile() or m.name.startswith('/') or '..' in Path(m.name).parts
               or not (m.name.startswith('app/') or m.name == 'requirements-worker.txt') for m in members):
            raise ValueError('worker 套件包含不安全路徑')
        for member in members:
            target = directory / member.name
            target.parent.mkdir(parents=True, exist_ok=True)
            with archive.extractfile(member) as source, target.open('wb') as output:
                shutil.copyfileobj(source, output)
    subprocess.run([sys.executable, '-m', 'venv', str(directory / '.venv')], check=True)
    python = directory / '.venv/bin/python'
    subprocess.run([str(python), '-m', 'pip', 'install', '-r', str(directory / 'requirements-worker.txt')], check=True)
    script = directory / 'start-node.sh'
    import shlex
    script.write_text('#!/bin/sh\nset -eu\ncd ' + shlex.quote(str(directory)) + '\nexec caffeinate -is ' +
                      shlex.quote(str(python)) + ' -m app.worker --config ' + shlex.quote(str(credentials)) + '\n')
    script.chmod(0o700)
    print(f'節點已註冊。執行 {script} 啟動；先用 python -m app.worker --config <憑證檔> --check 核對就緒狀態。')


if __name__ == '__main__':
    main()
