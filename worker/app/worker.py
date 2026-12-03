"""Mac agent. Only outbound authenticated HTTPS; the server owns durable data."""
import argparse
import fcntl
import hashlib
import importlib.metadata
import json
import os
import platform
import shutil
import sqlite3
import subprocess
import sys
import threading
import time
from pathlib import Path
from urllib.parse import quote, urlparse
import httpx
from .files import sha
from . import model_setup
CHUNK_BYTES = 16 * 1024 * 1024


def server_origin(value):
    value = value.rstrip('/')
    parsed = urlparse(value)
    if (not parsed.hostname or parsed.username or parsed.password or parsed.path not in ('','/')
            or parsed.query or parsed.fragment or parsed.scheme not in ('https','http')
            or parsed.scheme=='http' and parsed.hostname not in ('localhost','127.0.0.1','::1')):
        raise ValueError('節點需要 HTTPS server origin；HTTP 僅允許本機測試')
    return value


def readiness(configuration):
    from . import audit
    def label(kind):
        source=configuration.get(kind+'_source') or {}
        return source['repo'].split('/')[-1] if source.get('source')=='huggingface' else Path(configuration[kind]).name
    result = {'ready':False,'system':platform.system(),'machine':platform.machine(),'model_control':1,
              'model_config_version':configuration.get('model_config_version',0),
              'model_path':configuration['model'],'whisper_path':configuration['whisper'],
              'installation_dir':str(Path(configuration['_configuration_file']).parent) if configuration.get('_configuration_file') else '',
              'model':label('model'),'asr_model':label('whisper'),
              'versions':audit.versions()}
    if result['system']!='Darwin' or result['machine']!='arm64':
        return {**result,'reason':'需要 Apple Silicon macOS'}
    if not shutil.which('ffmpeg'):
        return {**result,'reason':'找不到 FFmpeg'}
    for key in ('model','whisper'):
        folder = Path(configuration[key]).expanduser()
        if not model_setup.model_complete(folder,key):
            return {**result,'reason':f'{key} 的本機模型檔案不完整'+('或缺少 chat template；請以 --resume --download-models 更新節點' if key=='model' else '')}
    try:
        import mlx.core as mx
        for package in ('mlx-lm','mlx-whisper','yt-dlp'):
            importlib.metadata.version(package)
        if not mx.metal.is_available():
            return {**result,'reason':'Metal GPU 無法使用'}
    except (ImportError,importlib.metadata.PackageNotFoundError) as error:
        return {**result,'reason':str(error)}
    return {**result,'ready':True,'reason':'模型與 GPU 就緒','installed_models':model_setup.inventory(configuration)}


class LeaseLost(RuntimeError):
    pass


class Agent:
    def __init__(self,configuration):
        self.config = configuration
        self.origin = server_origin(configuration['server_url'])
        self.cache = Path(configuration['cache']).expanduser().resolve()
        self.cache.mkdir(parents=True,exist_ok=True,mode=0o700)
        self.capabilities = readiness(configuration)
        self.current = None
        self.proc = None
        self.lost = threading.Event()
        self.stopping = threading.Event()
        self.finishing = threading.Event()
        self.heartbeat_ok = time.monotonic()
        self.lease_seconds = 180
        self.heartbeat_lock=threading.Lock()
        self.desired=None
        self.failed_model_version=0

    def request(self,method,path,**kwargs):
        headers = {'Authorization':'Bearer '+self.config['token'],'User-Agent':'LocalInvesting-Node/1.0',**kwargs.pop('headers',{})}
        with httpx.Client(base_url=self.origin,headers=headers,follow_redirects=False,
                          timeout=httpx.Timeout(180,connect=10)) as client:
            response = client.request(method,path,**kwargs)
        response.raise_for_status()
        if response.is_redirect:
            raise RuntimeError('節點 API 不允許重新導向')
        return response

    def progress(self):
        if not self.current:
            return {}
        database = self.cache/self.current['job_id']/'library.sqlite3'
        try:
            with sqlite3.connect(database,timeout=1) as c:
                row = c.execute('SELECT stage,progress FROM videos WHERE id=?',(self.current['video_id'],)).fetchone()
                if row:
                    return {'stage':row[0],'progress':min(99,row[1])}
        except sqlite3.Error:
            pass
        return {'stage':'節點準備資料','progress':0}

    def heartbeat(self):
        with self.heartbeat_lock:
            self._heartbeat()

    def _heartbeat(self):
        body = {'capabilities':self.capabilities}
        if self.current:
            body.update({'job_id':self.current['job_id'],'lease':self.current['lease'],**self.progress()})
        response = self.request('POST','/api/worker/heartbeat',json=body).json()
        self.heartbeat_ok = time.monotonic()
        self.lease_seconds = response['lease_seconds']
        self.desired=response.get('model_configuration')

    def save_configuration(self,configuration):
        path=self.config.get('_configuration_file')
        if path:
            path=Path(path)
            temporary=path.with_suffix('.tmp')
            descriptor=os.open(temporary,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
            os.fchmod(descriptor,0o600)
            with os.fdopen(descriptor,'w') as output:
                json.dump({k:v for k,v in configuration.items() if not k.startswith('_')},output)
            temporary.replace(path)
        self.config=configuration

    def sync_models(self):
        if self.current:
            return False
        desired=self.request('GET','/api/worker/configuration').json()
        self.desired=desired
        version=desired['version']
        if not version:
            return True
        if self.config.get('model_config_version')==version and desired['applied_version']==version and desired['status']=='applied':
            return self.capabilities['ready']
        if self.failed_model_version==version:
            return False
        self.capabilities={**self.capabilities,'ready':False,'reason':f'準備模型設定 v{version}'}
        self.heartbeat()
        self.request('POST','/api/worker/configuration',json={'version':version,'status':'applying','detail':'正在準備模型；下載完成後切換'})
        output=self.cache/f'model-configuration-{version}.json'
        previous=dict(self.config)
        try:
            body={'models':desired['configuration'],'current':{k:self.config[k] for k in model_setup.MODELS},
                  'root':str(self.config.get('models_dir',Path.home()/'Models/FinSight'))}
            with (self.cache/'model-configuration.log').open('a') as log:
                self.proc=subprocess.Popen([sys.executable,'-m','app.model_setup','--request',json.dumps(body),
                                            '--output',str(output),'--parent-pid',str(os.getpid()),'--validate-load'],stdout=log,stderr=log,
                                           env={**os.environ,'HF_HUB_OFFLINE':'0','HF_HUB_DISABLE_TELEMETRY':'1'})
                while self.proc.poll() is None:
                    if self.lost.is_set() or self.stopping.is_set():
                        raise LeaseLost('模型設定已停止')
                    if self.desired and self.desired['version']!=version:
                        raise RuntimeError('已有新的模型設定，停止套用舊版本')
                    self.stopping.wait(1)
                if self.proc.returncode:
                    tail=(self.cache/'model-configuration.log').read_text(errors='replace')[-700:]
                    raise ValueError('模型準備失敗：'+tail)
            paths=json.loads(output.read_text())
            latest=self.request('GET','/api/worker/configuration').json()
            if latest['version']!=version:
                return False
            configuration={**self.config,**paths,'model_config_version':version}
            for kind,spec in desired['configuration'].items():
                if spec['source']!='current':
                    folder=Path(paths[kind])
                    identity={'spec':spec,'config':sha(folder/'config.json')}
                    if spec['source']=='local':
                        identity['weights']=[(p.name,p.stat().st_size,p.stat().st_mtime_ns) for p in sorted([*folder.glob('*.safetensors'),*folder.glob('*.npz')])]
                    configuration[kind+'_key']=hashlib.sha256(json.dumps(identity,sort_keys=True).encode()).hexdigest()
                    configuration[kind+'_source']=spec
            caps=readiness(configuration)
            if not caps['ready']:
                raise ValueError(caps['reason'])
            self.save_configuration(configuration)
            self.capabilities=caps
            self.heartbeat()
            self.request('POST','/api/worker/configuration',json={'version':version,'status':'applied','detail':'模型已就緒；後續影片使用新設定'})
            self.failed_model_version=0
            return True
        except (ValueError,OSError,RuntimeError,httpx.HTTPError) as error:
            self.save_configuration(previous)
            self.failed_model_version=version
            self.capabilities={**readiness(previous),'ready':False,'reason':str(error)[-700:]}
            try:
                self.request('POST','/api/worker/configuration',json={'version':version,'status':'failed','detail':str(error)[-900:]})
                self.heartbeat()
            except httpx.HTTPError:
                pass
            return False
        finally:
            if self.proc and self.proc.poll() is None:
                self.proc.terminate()
                try:
                    self.proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    self.proc.kill();self.proc.wait()
            self.proc=None
            output.unlink(missing_ok=True)

    def beat_loop(self):
        while not self.stopping.wait(15):
            try:
                self.heartbeat()
            except (httpx.HTTPError,RuntimeError) as error:
                if isinstance(error,httpx.HTTPStatusError) and error.response.status_code==409 and (self.finishing.is_set() or not self.current):
                    continue # Completion may have committed before its response arrived.
                fatal = isinstance(error,httpx.HTTPStatusError) and error.response.status_code in (401,403,409)
                if fatal or self.current and time.monotonic()-self.heartbeat_ok>self.lease_seconds-20:
                    self.lost.set()
                    if self.proc and self.proc.poll() is None:
                        self.proc.terminate()
                # Do not log request headers or tokens.
                print('心跳暫時無法更新；已失去租約' if self.lost.is_set() else '心跳連線失敗，稍後重試',flush=True)

    def lease_headers(self):
        if self.lost.is_set():
            raise LeaseLost('節點憑證或租約失效')
        return {'X-Job-Lease':self.current['lease']}

    def download(self,item,folder):
        name = item['path']
        path = safe_path(folder,name)
        if path.exists() and sha(path)==item['sha256']:
            return
        path.parent.mkdir(parents=True,exist_ok=True)
        temporary = path.with_name(path.name+'.download')
        digest, count = hashlib.sha256(), 0
        headers = {'Authorization':'Bearer '+self.config['token'],'User-Agent':'LocalInvesting-Node/1.0',**self.lease_headers()}
        try:
            with httpx.Client(base_url=self.origin,headers=headers,follow_redirects=False,
                              timeout=httpx.Timeout(180,connect=10)) as client:
                with client.stream('GET',f"/api/worker/jobs/{self.current['job_id']}/input/{quote(name,safe='/')}") as response:
                    response.raise_for_status()
                    if response.is_redirect:
                        raise RuntimeError('不允許重新導向')
                    with temporary.open('wb') as output:
                        for chunk in response.iter_bytes(1024*1024):
                            self.lease_headers()
                            count += len(chunk)
                            if count>item['bytes']:
                                raise ValueError('下載內容大於清單宣告')
                            output.write(chunk);digest.update(chunk)
            if count!=item['bytes'] or digest.hexdigest()!=item['sha256']:
                raise ValueError('下載檔案指紋不一致')
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)

    def upload(self,path,folder):
        name = path.relative_to(folder).as_posix()
        expected = sha(path)
        total=path.stat().st_size
        if total>CHUNK_BYTES:
            with path.open('rb') as stream:
                offset=0
                while offset<total:
                    self.lease_headers()
                    stream.seek(offset)
                    payload=stream.read(CHUNK_BYTES)
                    for attempt in range(3):
                        try:
                            response=self.request('PUT',f"/api/worker/jobs/{self.current['job_id']}/chunks/{quote(name,safe='/')}",
                                params={'offset':offset,'total':total},content=payload,
                                headers={**self.lease_headers(),'X-Artifact-SHA256':expected,
                                         'X-Chunk-SHA256':hashlib.sha256(payload).hexdigest()})
                            break
                        except httpx.HTTPError as error:
                            if (attempt==2 or isinstance(error,httpx.HTTPStatusError)
                                    and error.response.status_code<500 and error.response.status_code!=429):
                                raise
                            if self.stopping.wait(2**attempt):
                                raise LeaseLost('節點正在停止')
                    received=response.json()['received']
                    if type(received) is not int or not offset+len(payload)<=received<=total:
                        raise ValueError('伺服器分段確認位置無效')
                    offset=received
            return
        def content():
            with path.open('rb') as stream:
                for chunk in iter(lambda:stream.read(1024*1024),b''):
                    self.lease_headers()
                    yield chunk
        self.request('PUT',f"/api/worker/jobs/{self.current['job_id']}/artifacts/{quote(name,safe='/')}",
                     headers={**self.lease_headers(),'X-Artifact-SHA256':expected,
                              'Content-Length':str(path.stat().st_size)},content=content())

    def upload_ready(self,folder,sent,finished=False):
        # Manifest / transcript files are commit markers from atomic local writes.
        paths = []
        if (folder/'raw/manifest.json').exists():
            # Preserve the media before metadata: a lease lost mid-upload must
            # not strand an immutable manifest without its original video.
            paths += sorted((folder/'raw').glob('*'),key=lambda p:(
                0 if p.name=='source.mp4' else 1 if p.name=='source.info.json' else 3 if p.name=='manifest.json' else 2,p.name))
        if (folder/'transcript.json').exists():
            paths += [folder/name for name in ('audio.wav','asr.raw.json','transcript.json','transcript.txt')]
        paths += sorted((folder/'analysis-chunks').glob('*.json'))
        paths += sorted((folder/'analysis-chunks').glob('*.txt'))
        if finished:
            paths += [folder/name for name in ('analysis.json','pipeline.log','worker.log')]
        for path in paths:
            if path.is_file() and not path.is_symlink():
                relative = path.relative_to(folder).as_posix()
                fingerprint = sha(path)
                if sent.get(relative)==fingerprint or path.suffix in ('.tmp','.part'):
                    continue
                self.upload(path,folder)
                sent[relative] = fingerprint

    def execute(self,job):
        self.current = job
        self.lost.clear()
        self.finishing.clear()
        workspace = self.cache/job['job_id']
        folder = workspace/'videos'/job['video_id']
        folder.mkdir(parents=True,exist_ok=True)
        sent = {}
        try:
            self.heartbeat()
            for item in job['inputs']:
                self.download(item,folder)
                sent[item['path']] = item['sha256'] # Already durable on the coordinator.
            environment = {**os.environ,'INVEST_DATA_DIR':str(workspace),
                           'MLX_MODEL':str(Path(self.config['model']).expanduser()),
                           'WHISPER_MODEL':str(Path(self.config['whisper']).expanduser())}
            environment.update({name:str(self.config.get(key,'')) for name,key in (
                ('INVEST_TEXT_MODEL_KEY','model_key'),('INVEST_ASR_MODEL_KEY','whisper_key'))})
            environment['INVEST_MODEL_SOURCES']=json.dumps({kind:self.config.get(kind+'_source') for kind in model_setup.MODELS})
            with (workspace/'agent.log').open('a') as log:
                self.proc = subprocess.Popen([sys.executable,'-m','app.pipeline',job['video_id'],
                                              '--parent-pid',str(os.getpid())],
                                             env=environment,stdout=log,stderr=log)
                while self.proc.poll() is None:
                    if self.lost.is_set():
                        raise LeaseLost('工作已重新分派或節點憑證已撤銷')
                    self.upload_ready(folder,sent)
                    self.stopping.wait(2)
                    if self.stopping.is_set():
                        raise KeyboardInterrupt()
            # Checkpoints inherited from an earlier lease may live only in that
            # lease's staging area. Include unchanged derived files in this job
            # before completion; raw files are already canonical on the server.
            for item in job['inputs']:
                if not item['path'].startswith('raw/') and sent.get(item['path'])==item['sha256']:
                    sent.pop(item['path'])
            self.upload_ready(folder,sent,finished=True)
            database = workspace/'library.sqlite3'
            with sqlite3.connect(database) as c:
                c.row_factory = sqlite3.Row
                row = c.execute('SELECT * FROM analysis_runs ORDER BY started_at DESC LIMIT 1').fetchone()
                if row is None:
                    raise RuntimeError('分析程序沒有產生執行紀錄')
                record = dict(row)
            body = {'elapsed_seconds':record['elapsed_seconds'] or 0,
                    **{key:json.loads(record[key]) for key in ('stages','versions','cache')},'error':record['error']}
            self.finishing.set()
            if self.proc.returncode==0 and record['status']=='complete':
                self.request('POST',f"/api/worker/jobs/{job['job_id']}/complete",headers=self.lease_headers(),json=body)
                self.current = None
                print(f"完成 {job['video_id']}，結果已保存至 Linux server",flush=True)
                # Only acknowledged jobs are removed. Failed work stays for diagnostics.
                self.proc = None
                shutil.rmtree(workspace)
            else:
                self.request('POST',f"/api/worker/jobs/{job['job_id']}/fail",headers=self.lease_headers(),json=body)
                self.current = None
        except LeaseLost:
            print('租約失效，停止本機分析；不提交過期結果',flush=True)
        except (httpx.HTTPError,RuntimeError,ValueError,OSError,sqlite3.Error) as error:
            print(f"工作 {job['video_id']} 未完成：{type(error).__name__}；暫存保留",flush=True)
            if isinstance(error,httpx.HTTPStatusError) and error.response.status_code==422 and self.current:
                self.finishing.set()
                try:
                    self.request('POST',f"/api/worker/jobs/{job['job_id']}/fail",headers=self.lease_headers(),
                                 json={'elapsed_seconds':0,'error':'結果驗證失敗：'+error.response.text[:1000]})
                except (httpx.HTTPError,LeaseLost):
                    pass
        finally:
            if self.proc and self.proc.poll() is None:
                self.proc.terminate()
                try:
                    self.proc.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    self.proc.kill();self.proc.wait()
            self.proc = None
            self.current = None

    def run(self):
        with (self.cache/'agent.lock').open('a') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
            self.heartbeat()
            beat = threading.Thread(target=self.beat_loop,daemon=True)
            beat.start()
            try:
                while not self.stopping.is_set():
                    if self.lost.is_set():
                        raise LeaseLost('節點憑證失效，請重新註冊或確認租約')
                    try:
                        if not self.sync_models():
                            self.stopping.wait(10)
                            continue
                    except httpx.HTTPError:
                        self.stopping.wait(10)
                        continue
                    if not self.capabilities['ready']:
                        print(self.capabilities['reason'],flush=True)
                        self.stopping.wait(30)
                        self.capabilities = readiness(self.config)
                        continue
                    try:
                        response = self.request('POST','/api/worker/claim')
                        if response.status_code==204:
                            self.stopping.wait(10)
                        else:
                            self.execute(response.json())
                    except httpx.HTTPError as error:
                        if isinstance(error,httpx.HTTPStatusError) and error.response.status_code in (401,403):
                            raise LeaseLost('節點認證失敗')
                        self.stopping.wait(10)
            except KeyboardInterrupt:
                pass
            finally:
                self.stopping.set()
                beat.join(timeout=3)


def safe_path(folder,name):
    if not isinstance(name,str) or '\\' in name:
        raise ValueError('不安全的輸入檔案路徑')
    path = (folder/name).resolve()
    if not path.is_relative_to(folder.resolve()) or path==folder.resolve():
        raise ValueError('輸入檔案超出工作目錄')
    return path


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--config',type=Path,required=True)
    parser.add_argument('--check',action='store_true')
    args = parser.parse_args()
    if args.config.stat().st_mode & 0o077:
        parser.error('節點憑證檔只允許擁有者讀寫，請 chmod 600')
    configuration = json.loads(args.config.read_text())
    configuration['_configuration_file']=str(args.config.resolve())
    if args.check:
        print(json.dumps(readiness(configuration),ensure_ascii=False,indent=2))
    else:
        Agent(configuration).run()


if __name__=='__main__':
    main()
