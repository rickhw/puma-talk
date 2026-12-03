"""Short-lived GPU process; leaves the untouched ASR output on disk."""
import json
import os
import sys
os.environ['HF_HUB_OFFLINE'] = '1'
os.environ['HF_HUB_DISABLE_TELEMETRY'] = '1'
import mlx_whisper

if __name__ == '__main__':
    result = mlx_whisper.transcribe(sys.argv[1], path_or_hf_repo=sys.argv[3], language='zh',
                                   verbose=False, condition_on_previous_text=False)
    with open(sys.argv[2], 'w') as f:
        json.dump(result, f, ensure_ascii=False, indent=2)
