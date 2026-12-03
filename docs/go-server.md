# PUMA TALKS：Go server 與 Mac worker

此分支將既有內容改為可查詢的研究資料庫。參考 local-investing 的集中資料、Mac 節點、Google 登入及管理分工；server 使用 Go，Mac Agent 保留 Python／MLX。既有 `scripts/` 資料工具與靜態建置仍可使用。

改版前保留點：`pre-go-server-20261203`（`8652494`，已推送）。實作分支：`feature/go-server-architecture`。本文描述程式能力；不表示正式網站已切換或真實 Google／GPU／Linux 環境已驗收。

## 閱讀與管理

| 入口 | 可做的事 | 權限 |
| --- | --- | --- |
| `/`、`/#videos` | 影片卡片、標題／頻道／逐字稿搜尋、分類、形式及排序 | 公開閱讀 |
| `/interviews/<原 slug>/`、`/#video/<id>` | 同一 YouTube 播放器、摘要引證、逐字稿搜尋、時間跳轉、分享 | 公開閱讀 |
| `/#knowledge` | 按文章關鍵字跨影片探索，連回已有的摘要引證 | 公開閱讀 |
| `/english-press/`、`/#press` | 中英文標題、媒體、類型與原文閱讀索引 | 公開閱讀 |
| `/rankings/views/` 等既有網址 | 原有完整排行榜及社群 metadata | 公開閱讀 |
| `/#archive`、影片「原始檔案」 | 來源 JSON／節點處理檔案下載 | 已登入；`runs/` 管理員限定 |
| `/#channels` | 頻道、關鍵字、每日多時段／星期／時區、手動掃描與紀錄 | 管理員 |
| `/#nodes` | 節點註冊、啟停、重註冊、模型路徑設定及歷史 | 管理員 |
| `/#runs` | 節點、模型、狀態、耗時及錯誤 | 管理員 |

訪客與唯讀登入者看不到管理入口；直接呼叫管理 API 也會拒絕。寫入權限由 server 的 `WRITE_EMAILS` 白名單決定，節點 Bearer token 不具有網頁管理權限。所有網頁寫入驗證 session、CSRF token 與 Origin。

`PUBLIC_READ=false` 時內容 API、文章、報導、排行及靜態內容 JSON 都需要登入；根頁保留登入入口。下載檔案始終需要登入。此設定不是多租戶或細分 RBAC。

主題使用既有五個 PUMA 分類；舊關鍵字保持「文章支持的主題」，沒有為它們自動補百科定義。音樂、多人活動、剪輯、節錄範圍與未人工覆核狀態照原資料保存。影片數不等於獨立專訪場次。

## 分工與資料

```text
讀者／管理員 ─HTTPS─ Go server（單一 coordinator）
                       ├─ SQLite WAL：內容、session、節點、租約、排程、履歷
                       ├─ 原始 JSON／影片／逐字稿／每次執行檔案
                       ├─ yt-dlp：頻道發現與公開數字更新，無模型推論
                       └─ HTTPS 主動領取工作 ← Mac Python Agent
                                                  └─ FFmpeg → Whisper → MLX 文字模型
```

SQLite 與檔案使用同一主機的本機磁碟。不要多副本啟動 server，也不要跨機器分享 SQLite。Go SQLite 驅動使用 CGO，原生建置需要 C 編譯器；Dockerfile 已包含建置環境。

```text
runtime/                       # 不提交 Git
  library.sqlite3
  videos/<video-id>/legacy/     # 舊六份 JSON，原始位元組不變
  videos/<video-id>/runs/<job>/ # 已驗證結果與每次分析檔案
  incoming/<job>/               # 工作上傳與續跑 checkpoint
.node/puma/                    # Mac 節點，不提交 Git
  agent.credentials.json       # 權限 0600
  .venv/ app/ start-node.sh
  cache/<job>/
```

server 是新節點結果的正式來源。`data/<slug>/` 則保留為歷史種子資料與既有靜態工具的來源；新 server 結果不會自動寫回 Git。兩者不能同時編輯後期待自動合併。

## 本機啟動與歷史資料匯入

需 Go 1.24+、C 編譯器、Node.js 24；掃描／統計另需 yt-dlp 與 Deno。純閱讀已有資料不需 Python AI 套件或 GPU。

```sh
npm test
npm run build
go test ./...
mkdir -p .cache
go build -o .cache/puma-server ./cmd/puma-server
.cache/puma-server --data .cache/puma-preview --import data
.cache/puma-server --data .cache/puma-preview
# http://127.0.0.1:8080
```

匯入命令只匯入後結束；不會在每次 server 啟動時覆蓋資料。現有 172 筆及四個共用資源會進入資料庫。原始六份文件逐位元組保留，檢查影片 ID、固定 slug 與原稿來源 hash；不重跑 ASR／LLM、不將舊資料偽裝為新節點執行。完整摘要、校對稿及封面的既有檢查仍由 `npm test`／`npm run build` 負責。

相同來源重跑匯入為 0 筆新增。已有 ID 的文件改變時會報衝突，不能默默覆蓋 server 的新內容；先備份並針對該篇協調。匯入失敗可能留下未被資料庫引用的 `legacy/` 檔案，資料庫交易會回滾。封面仍由建置後的 `dist/assets/covers/` 提供，部署時需同時保存對應資產。

原有文章 slug／`?t=`、舊 `?v=<id>` 連結持續可用。Go 文章頁回傳 canonical／OG 封面，並讀取既有公開 GTM 設定。靜態備援 `dist/` 與 Python CLI 不受新 server 影響。

## Docker 與正式部署準備

需要你提供／確認的項目：

1. **Linux 主機或 VM**：Docker Compose、單一服務、本機持久磁碟與備份空間。Go server 不需要 GPU。舊資料只有 JSON／封面；新節點會保留原片與 WAV，磁碟需求依片長累加，需自行規劃保留量。
2. **測試網域與 HTTPS**：可用 Caddy 或 Cloudflare Tunnel。先使用新測試網域驗收，再將正式域名由 GitHub Pages 切換；現有正式站不會因推送此分支而切換。
3. **Google OAuth Web application**：Client ID、Client Secret，以及 redirect URI `https://<新網域>/auth/google/callback`。本機可另外登記 `http://127.0.0.1:8080/auth/google/callback`。需要同意畫面／測試使用者設定與管理員 email 白名單。秘密直接設定在主機 `.env`，不需貼在對話或提交 Git。[Google 設定說明](https://developers.google.com/identity/openid-connect/openid-connect)
4. **Apple Silicon Mac**：FFmpeg、Python 3.11+、原有文字與 Whisper 模型的實際目錄。可重用模型權重，PUMA 節點需獨立目錄與新憑證，不共用另一站的 token／cache。
5. **切換時的排程**：目前 GitHub 每日統計仍更新靜態站。切換正式來源後，另排 server 的數字更新與備份，避免將兩套來源誤認為同步。

```sh
cp .env.example .env
# 編輯 PUBLIC_URL、WRITE_EMAILS、GOOGLE_CLIENT_ID、GOOGLE_CLIENT_SECRET
# Docker Compose 會讀取 .env；原生 Go 啟動則使用 shell／service manager 的環境變數。
docker compose build
docker compose run --rm server --import /app/seed/data
docker compose up -d
docker compose logs --tail=50 server
```

範例只綁定主機 `127.0.0.1:8080`。依 [Caddy 範本](../deploy/Caddyfile.example) 或自己的 Tunnel 提供 HTTPS；`PUBLIC_URL` 必須與實際 origin 相同，代理需保留這個 Host。`/api/health` 僅表示資料庫及設定可用，不代表登入／節點已驗收。

部署後的既有公開數字可用下列命令更新；例如另以 cron 於台灣 03:10 執行。失敗影片保留前次成功數字與時間，不將缺值改成 0；命令會回報成功／失敗數並於部分失敗時回傳非零。此命令不重建 GitHub Pages，也不修改 Git 資料。

```sh
docker compose exec -T server puma-server --refresh-statistics
```

本機沒有啟動 Docker daemon 時，只能驗證 Compose 設定；Linux image 建置由新 `Go coordinator` CI 工作另行驗證。現有 Pages workflow 保持原本行為。

## Mac 節點與協定

管理員登入 → 分析節點 → 新增節點，取得一次性 15 分鐘註冊碼；在本 repo 的 Mac 執行：

```sh
python3 scripts/register_node.py \
  --server https://<新網域> \
  --node <節點 ID> --code <一次性碼> \
  --model /path/to/text-model --whisper /path/to/whisper-model
.node/puma/start-node.sh
```

註冊工具建立獨立 venv、下載已認證 worker 套件、寫入 0600 憑證及前景啟動腳本。模型需事先存在；不會自動重下載既有模型，也不自動安裝 LaunchAgent。若註冊後下載／套件安裝失敗，憑證會留在該目錄；可由管理頁重新註冊到新目錄，舊憑證隨即撤銷。

worker 的 `worker.py`、`store.py`、`audit.py`、模型準備、檔案與轉錄模組沿用 local-investing **`b124d6d70be2c716d0f1fa1c9d18089faf39644a`**。保留 `INVEST_*` 內部環境名稱及原節點 HTTP 協定以相容 Agent；它們不是金融領域分類。調整僅限獨立工作目錄設定、PUMA 提示詞、五個分類與 `puma-v1` 快取版本。未複製參考站的私人設定、帳號、憑證或資料。

- 心跳 15 秒、就緒時效 90 秒、租約 180 秒；每個節點一次一部影片，過期會重新排隊。
- 舊工作結果必須帶正確節點及租約；停用、重註冊與撤銷後舊 token／租約失效；停用後再啟用需重新註冊。
- 已完成上傳且指紋相符的 checkpoint 可供重試／新租約使用。未傳完的分段仍留在該次 server staging，後續新租約會重傳該檔。
- 16 MiB 分段；單檔 4 GiB、單次工作 16 GiB。完成前檢查來源 MP4、來源 metadata ID、manifest、逐字稿／來源 hash、完整分塊覆蓋、精確引文與時間碼。
- 模型變更在節點空閒時套用；失敗保留舊模型並停止接新工作，歷史與實際分析模型分開記錄。介面支援沿用與本機路徑；API 另接受固定 40 碼 commit 的 Hugging Face 來源，未提供 server 自動解析浮動 revision 或 preset catalog。
- 新分析針對可辨識的華語談話。混合語言、多人活動的精選時段、音樂 metadata-only、人工判定及複雜修正仍使用原 PUMA CLI 工作流，不宣稱已自動完成領域審稿。

頻道設定預設以「沈伯洋／Puma Shen」篩標題或描述後加入分析佇列。日期來自 YouTube upload_date，並非拍攝日期；關鍵字符合也不代表完整內容已人工確認。掃描 uploads 與已結束 streams，略過直播／預告／後製中項目，合併後套用數量上限。有限搜尋不是全站完整掃描。停用／刪除頻道不取消已排隊影片，也不刪歷史內容。

## 備份、回復與驗收

停止 server 後，整體備份 Docker volume `puma-state`（SQLite、WAL／SHM 如仍存在及對應全部檔案），並保留同版本 image／封面資產與主機 `.env` 的安全備份。不要只複製正在寫入的 SQLite 單一檔案。Mac 完成後會清除成功的 job cache，它不是正式備份。現階段沒有自動清理／保留期限 UI，`incoming/` 與歷史檔案會持續累積。

回復到舊站可使用保留 tag 建置靜態站；server 新產生的影片不會自動出現在舊 Git 資料，需先匯出／整理，不能宣稱 tag 含切換後的新內容。

```sh
go test -race ./...
go vet ./...
npm test
npm run build
python3 -m compileall -q worker scripts/register_node.py
# 使用測試環境安裝 httpx 後，驗證原 Agent 的真實 HTTP 協定（不跑 GPU）
.venv/bin/python tests/worker_protocol.py
docker compose config --quiet
```

Go 測試包含角色／CSRF、惡意路徑與來源、重複新增、租約／撤銷、checkpoint、分段校驗、錯誤引文拒絕、有效結果與重複完成、固定模型 revision、排程／DST、非公開內容與完整歷史匯入。前端測試驗證來源轉義、同播放器跳轉與管理頁可見範圍。

正式切換前仍需實際驗收：Google 管理員／唯讀登入、Mac GPU 端到端一部影片、Linux image／持久卷還原、桌面與手機畫面、HTTPS／網域與原文章 OG 擷取。尚未驗收的外部環境不以單元測試代替。

## Cloudflare Tunnel 與檔案 secrets

若主機已備妥 credentials 檔案，可使用獨立的 Compose override；基本本機預覽不必掛載 secrets。檔案請放在 app home 的 `secrets/`，此目錄同時由 Git 與 Docker build context 排除。

```text
secrets/google-sso_client-id
secrets/google-sso_client-secret
secrets/cfn-tunnel-token
```

`.env` 只保存非機密設定，例如 `PUBLIC_URL=https://archive.example.com`、`WRITE_EMAILS`、`PUMA_HTTP_PORT`（主機 loopback 檢查埠）及 `PUMA_SECRETS_GID`（有權讀取上述檔案的主機群組數字 ID）。Go 直接讀取 `GOOGLE_CLIENT_ID_FILE`／`GOOGLE_CLIENT_SECRET_FILE`；已宣告的檔案不可讀或為空時啟動失敗，不回退使用其他值。cloudflared 使用官方的 [`--token-file`](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/run-parameters/#token-file)，秘密值不會放進容器環境或命令列。

Compose 的本機 file secret 是 bind mount，不依賴 uid／gid／mode 宣告重寫檔案權限。可將 `secrets/` 設為 0700、檔案設為 0640，並讓兩個容器以 `group_add` 加入專用讀取群組。不要將檔案設為所有人可讀，也不要為了讀 secret 改成 root 執行服務。

```sh
docker compose -f compose.yaml -f deploy/compose.tunnel.yaml build server
docker compose -f compose.yaml -f deploy/compose.tunnel.yaml run --rm server --import /app/seed/data
docker compose -f compose.yaml -f deploy/compose.tunnel.yaml up -d
```

Cloudflare 的公開 hostname 路由設定：service type **HTTP**，service URL **`http://server:8080`**。`server` 是同一 Compose 網路內的服務名稱；主機端映射的埠號不影響這個 URL。HTTP Host Header 保留公開 hostname，或明確設成 `PUBLIC_URL` 的 hostname；不要改成 `server`。OAuth redirect URI 是 `PUBLIC_URL` 加上 `/auth/google/callback`。

可從 server 容器內讀取 `http://tunnel:2000/ready` 核對 Tunnel 連線，再從公開 HTTPS 網域檢查 `/api/health`、影片及登入重新導向。Tunnel 已連線與公開 hostname 已正確路由是不同階段。
