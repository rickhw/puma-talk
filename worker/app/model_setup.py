"""Model files, pinned catalog and preparation; imports safely without MLX."""
import json
import os
import subprocess
import re
import shutil
import sys
from pathlib import Path

# Fixed public model revisions; analysis continues to use only local weights.
MODELS={
    'model':('mlx-community/Qwen3-4B-Instruct-2507-4bit','50d427756c6b1b2fe0c0a10f67fbda1fc8e82c1b'),
    'whisper':('mlx-community/whisper-large-v3-turbo','a4aaeec0636e6fef84abdcbe3544cb2bf7e9f6fb'),
}
MODEL_MARKER='.finsight-download.json'
MODEL_PATTERNS=['*.json','*.safetensors','*.npz','*.model','*.txt','*.tiktoken','*.jinja']
CATALOG=[
    {'id':'qwen3-4b-4bit','kind':'model','name':'Qwen3 4B Instruct · 4-bit','repo':MODELS['model'][0],'revision':MODELS['model'][1],'bytes':2280000000},
    {'id':'qwen38-27b-4bit','kind':'model','name':'Qwen3.8-27B-MLX-4bit','repo':'mlx-community/Qwen3.8-27B-4bit','revision':'b935172e4bb5dcd0543774a34748fb92422e3027','bytes':16074310928},
    {'id':'qwen38-27b-8bit','kind':'model','name':'Qwen3.8-27B-MLX-8bit','repo':'mlx-community/Qwen3.8-27B-8bit','revision':'1159008f24a3f97d7afd366fcfee9a79f3bd2b94','bytes':29524341317},
    {'id':'whisper-turbo','kind':'whisper','name':'Whisper large-v3-turbo','repo':MODELS['whisper'][0],'revision':MODELS['whisper'][1],'bytes':1610000000},
]


def model_spec(value,kind,unresolved=False):
    if not isinstance(value,dict):
        raise ValueError('模型設定必須是 object')
    source=value.get('source')
    if source=='current':
        return {'source':'current'}
    if source=='preset':
        selected=next((m for m in CATALOG if m['id']==value.get('id') and m['kind']==kind),None)
        if not selected:
            raise ValueError('未知的模型選項')
        return {'source':'huggingface',**{k:selected[k] for k in ('repo','revision','bytes')}}
    if source=='local':
        path=value.get('path','')
        if (not isinstance(path,str) or not path.startswith(('/','~/')) or len(path)>2000
                or any(ord(c)<32 for c in path)):
            raise ValueError('本機模型請填寫絕對路徑或 ~/ 開頭的路徑')
        return {'source':'local','path':path}
    if source=='huggingface':
        repo=value.get('repo','')
        revision=value.get('revision','')
        if (not isinstance(repo,str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,95}',repo)
                or '..' in repo or '--' in repo or repo.endswith('.git')):
            raise ValueError('請填寫 Hugging Face 的 owner/model，不接受網址或命令')
        if not isinstance(revision,str) or not (re.fullmatch(r'[a-f0-9]{40}',revision) or unresolved and not revision):
            raise ValueError('模型 revision 必須是 40 碼 commit SHA；留空由伺服器查詢')
        size=value.get('bytes',0)
        if type(size) is not int or not 0<=size<=512*1024**3:
            raise ValueError('模型大小無效')
        return {'source':source,'repo':repo,'revision':revision,'bytes':size}
    raise ValueError('未知的模型來源')


def model_complete(folder,kind):
    try:
        config=json.loads((folder/'config.json').read_text())
        weights=list(folder.glob('*.safetensors'))+list(folder.glob('*.npz'))
        if not isinstance(config,dict) or not weights or any(not p.is_file() or p.stat().st_size==0 for p in weights):
            return False
        for index in folder.glob('*.safetensors.index.json'):
            mapping=json.loads(index.read_text())['weight_map']
            if not isinstance(mapping,dict) or not mapping:
                return False
            for name in set(mapping.values()):
                if not isinstance(name,str) or Path(name).name!=name or not (folder/name).is_file() or (folder/name).stat().st_size==0:
                    return False
        if kind=='whisper':
            return 'n_mels' in config
        tokenizer_config=json.loads((folder/'tokenizer_config.json').read_text())
        if not isinstance(tokenizer_config,dict):
            return False
        templates=[folder/'chat_template.jinja',folder/'chat_templates/default.jinja']
        has_template=bool(tokenizer_config.get('chat_template')) or any(
            p.is_file() and p.read_text().strip() for p in templates)
        return bool(config.get('model_type') and has_template
                    and any((folder/name).is_file() and (folder/name).stat().st_size for name in ('tokenizer.json','tokenizer.model')))
    except (OSError,ValueError,KeyError,TypeError):
        return False


def model_location(kind,explicit=None,configuration=None):
    if explicit is not None:
        return explicit.expanduser().resolve()
    if configuration:
        return Path(configuration[kind]).expanduser().resolve()
    name=MODELS[kind][0].split('/')[-1]
    alias='qwen' if kind=='model' else 'whisper'
    home=Path.home()
    candidates=[home/'Models'/alias,home/'Models'/name,Path.cwd()/'.models'/alias,Path.cwd()/'.models'/name]
    shared=[Path.cwd().parent/'puma-talk/.models',home/'Repos/ai-lab/puma-talk/.models',home/'repos/ai-lab/puma-talk/.models']
    for root in shared:
        candidates.extend(root/n for n in ([name,'Qwen3.8-27B-MLX-8bit'] if kind=='model' else [name]))
    for folder in candidates:
        if model_complete(folder,kind):
            return folder.resolve()
    return home/'Models'/name


def check_download_destination(folder,kind,repo=None,revision=None):
    """Never mix a new default model into someone else's incomplete weights."""
    marker=folder/MODEL_MARKER
    if marker.exists():
        if json.loads(marker.read_text())!={'repo':repo or MODELS[kind][0],'revision':revision or MODELS[kind][1]}:
            raise ValueError(f'{folder} 屬於其他模型版本；請指定新的模型目錄')
    elif folder.exists() and any(p.name!='.DS_Store' for p in folder.iterdir()):
        raise ValueError(f'{folder} 已有不完整模型或其他檔案；請補齊原模型，或指定新的空目錄以免覆寫')


def download_model(python,folder,kind,repo=None,revision=None,in_process=False):
    repo,revision=repo or MODELS[kind][0],revision or MODELS[kind][1]
    check_download_destination(folder,kind,repo,revision)
    folder.mkdir(parents=True,exist_ok=True)
    (folder/MODEL_MARKER).write_text(json.dumps({'repo':repo,'revision':revision}))
    code=('import sys; from huggingface_hub import snapshot_download; '
          'snapshot_download(repo_id=sys.argv[1],revision=sys.argv[2],local_dir=sys.argv[3],'
          f'allow_patterns={MODEL_PATTERNS!r})')
    print(f'下載 {repo} → {folder}（中斷後可用 --resume 繼續）',flush=True)
    if in_process:
        os.environ['HF_HUB_OFFLINE']='0'
        os.environ['HF_HUB_DISABLE_TELEMETRY']='1'
        from huggingface_hub import snapshot_download
        snapshot_download(repo_id=repo,revision=revision,local_dir=folder,
                          allow_patterns=MODEL_PATTERNS)
    else:
        subprocess.run([str(python),'-c',code,repo,revision,str(folder)],check=True,
                       env={**os.environ,'HF_HUB_OFFLINE':'0','HF_HUB_DISABLE_TELEMETRY':'1'})
    if not model_complete(folder,kind):
        raise ValueError(f'{folder} 模型下載後仍不完整，請用原指令加 --resume 重試')


def prepare_spec(value,kind,current,root,python=None,in_process=False):
    spec=model_spec(value,kind)
    if spec['source'] in ('current','local'):
        folder=Path(current if spec['source']=='current' else spec['path']).expanduser().resolve()
        if not model_complete(folder,kind):
            raise ValueError(f'{folder} 找不到完整的本機模型')
        return str(folder)
    # Prefer a previously downloaded exact revision, never guess by directory name.
    candidates=[Path(current).expanduser(),Path.home()/'Models'/spec['repo'].split('/')[-1]]
    folder=Path(root).expanduser()/spec['repo']/spec['revision'][:12]
    for candidate in candidates:
        if (candidate/MODEL_MARKER).is_file():
            marker=json.loads((candidate/MODEL_MARKER).read_text())
            if marker=={'repo':spec['repo'],'revision':spec['revision']}:
                folder=candidate
                break
    if not model_complete(folder,kind):
        folder.parent.mkdir(parents=True,exist_ok=True)
        existing=sum(p.stat().st_size for p in folder.rglob('*') if p.is_file()) if folder.exists() else 0
        required=max(0,spec['bytes']-existing)+1024**3
        if shutil.disk_usage(folder.parent).free<required:
            raise ValueError(f'模型下載需要額外約 {required/1024**3:.1f} GiB 可用磁碟空間')
        download_model(python or sys.executable,folder,kind,spec['repo'],spec['revision'],in_process)
    check_download_destination(folder,kind,spec['repo'],spec['revision'])
    return str(folder.resolve())


def chat_prompt(tokenizer,messages):
    if not getattr(tokenizer,'chat_template',None):
        raise ValueError('文字模型缺少 chat template；請停止節點後以 --resume --download-models 更新，'
                         '補齊同一模型版本的 chat_template.jinja；本機自備模型請補齊原廠模板')
    prompt=tokenizer.apply_chat_template(messages,tokenize=True,add_generation_prompt=True,enable_thinking=False)
    if not prompt:
        raise ValueError('文字模型 chat template 未產生有效的分析提示')
    return prompt


def inventory(configuration):
    candidates=[Path(configuration[k]).expanduser() for k in MODELS]
    root=Path(configuration.get('models_dir',Path.home()/'Models/FinSight'))
    candidates+=list(root.glob('*/*/*'))[:12]
    result=[]
    for folder in dict.fromkeys(candidates):
        kind='whisper' if model_complete(folder,'whisper') else 'model'
        if not model_complete(folder,kind):
            continue
        name=folder.name
        if (folder/MODEL_MARKER).is_file():
            marker=json.loads((folder/MODEL_MARKER).read_text())
            name=marker['repo'].split('/')[-1]+'@'+marker['revision'][:12]
        item={'kind':kind,'name':name,'path':str(folder.resolve()),
              'bytes':sum(p.stat().st_size for p in [*folder.glob('*.safetensors'),*folder.glob('*.npz')])}
        if len(json.dumps(result+[item]))<9000:
            result.append(item)
    return result


if __name__=='__main__':
    import argparse
    import signal
    import threading
    import time
    parser=argparse.ArgumentParser()
    parser.add_argument('--request',required=True)
    parser.add_argument('--output',type=Path,required=True)
    parser.add_argument('--parent-pid',type=int,required=True)
    parser.add_argument('--validate-load',action='store_true')
    args=parser.parse_args()
    def watch_parent():
        while os.getppid()==args.parent_pid:
            time.sleep(2)
        os.kill(os.getpid(),signal.SIGTERM)
    threading.Thread(target=watch_parent,daemon=True).start()
    body=json.loads(args.request)
    paths={kind:prepare_spec(body['models'][kind],kind,body['current'][kind],body['root'],in_process=True) for kind in MODELS}
    if args.validate_load:
        import gc
        os.environ['HF_HUB_OFFLINE']='1'
        import huggingface_hub.constants
        huggingface_hub.constants.HF_HUB_OFFLINE=True
        import mlx.core as mx
        from mlx_lm import load
        model,tokenizer=load(paths['model'])
        chat_prompt(tokenizer,[{'role':'system','content':'輸出 JSON。'},{'role':'user','content':'測試'}])
        del model,tokenizer
        gc.collect();mx.clear_cache()
        from mlx_whisper.load_models import load_model
        whisper=load_model(paths['whisper'],dtype=mx.float16)
        del whisper
        gc.collect();mx.clear_cache()
    temporary=args.output.with_suffix('.tmp')
    temporary.write_text(json.dumps(paths))
    temporary.replace(args.output)
