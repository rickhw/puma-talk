package server

import "path/filepath"

// Keep complete provenance in authenticated source files; public pages show model
// identity without exposing an analyst's local filesystem layout.
func publicProvenance(p Object) {
	for _, key := range []string{"model", "asr_model"} {
		if value := str(p[key]); value != "" && filepath.IsAbs(value) {
			p[key] = filepath.Base(value)
		}
	}
	if source := obj(p["model_source"]); source["source"] == "local" {
		delete(p, "model_source")
	}
}
func publicVideo(v Object) Object {
	if v["error"] != nil {
		v["error"] = "分析未完成，維護者可查看執行紀錄。"
	}
	publicProvenance(obj(obj(v["article"])["provenance"]))
	publicProvenance(obj(obj(v["analysis"])["provenance"]))
	return v
}
