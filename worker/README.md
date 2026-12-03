# Python Mac worker

Agent 與執行方式沿用 local-investing（來源提交與差異見 [Go server 指南](../docs/go-server.md)），server 已改用 Go。`app.worker` 是原 Agent；`pipeline.py` 的提示詞及 `analysis_contract.py` 的領域分類改為 PUMA、版本 `puma-v1`，避免沿用金融分析快取。

不要在 Go server 上安裝 MLX 或啟動推論。節點以獨立 venv 與憑證運作；`app/config.py` 的 DATA 指向工作 cache，不是 repo 的 `data/`。原 PUMA `scripts/` 仍保留，歷史 172 筆資料不需重跑模型。

從 repo 執行 `python3 scripts/register_node.py --help` 查看註冊方式。模型切換、GPU、FFmpeg、憑證與正式站設定依部署指南驗收。
