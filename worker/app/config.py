"""Worker-only settings. INVEST_* names preserve the upstream node protocol."""
import os
from pathlib import Path
from dotenv import load_dotenv
ROOT = Path(__file__).resolve().parent.parent
load_dotenv(ROOT / '.env', override=False)
DATA = Path(os.environ.get('INVEST_DATA_DIR', ROOT / 'runtime')).resolve()
DATA.mkdir(parents=True, exist_ok=True)
MODEL = Path(os.environ.get('MLX_MODEL', ROOT / '.models/qwen')).expanduser()
WHISPER = Path(os.environ.get('WHISPER_MODEL', ROOT / '.models/whisper')).expanduser()
SAMPLES = []
