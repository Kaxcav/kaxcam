# 🏛️ Organograma Estrutural Vivo — kaxcam

> **Revisão:** `5` · **Estado Global CMMI:** `PlannedAndLocked` · **Fonte Canônica:** `docs/cmmi/organograma.json`

## 1. Plano 1 — Arquitetura do Software (WBS)

```mermaid
flowchart TD
    N_root_kaxcam["ProductRoot: kaxcam<br/>[PlannedAndLocked]"]
    N_sub_docs["Subsystem: docs<br/>[domain]"]
    N_sub_ws["Subsystem: ws<br/>[domain]"]
    N_sub_config["Subsystem: config<br/>[domain]"]
    N_sub_tlscert["Subsystem: tlscert<br/>[domain]"]
    N_sub_auth["Subsystem: auth<br/>[domain]"]
    N_sub_h264["Subsystem: h264<br/>[domain]"]
    N_sub_ivf["Subsystem: ivf<br/>[domain]"]
    N_sub_pipeline["Subsystem: pipeline<br/>[domain]"]
    N_sub_web["Subsystem: web<br/>[domain]"]
    N_sub_root_files["Subsystem: root-files<br/>[domain]"]
    N_sub_scripts["Subsystem: scripts<br/>[domain]"]
    N_sub_tools["Subsystem: tools<br/>[domain]"]
    N_sub_v4l2["Subsystem: v4l2<br/>[domain]"]
    N_sub_output["Subsystem: output<br/>[domain]"]
    N_sub_hub["Subsystem: hub<br/>[domain]"]
    N_sub_server["Subsystem: server<br/>[domain]"]
    N_sub_adb["Subsystem: adb<br/>[domain]"]
    N_sub_cmd["Subsystem: cmd<br/>[domain]"]

    N_root_kaxcam --> N_sub_docs
    N_root_kaxcam --> N_sub_ws
    N_root_kaxcam --> N_sub_config
    N_root_kaxcam --> N_sub_tlscert
    N_root_kaxcam --> N_sub_auth
    N_root_kaxcam --> N_sub_h264
    N_root_kaxcam --> N_sub_ivf
    N_root_kaxcam --> N_sub_pipeline
    N_root_kaxcam --> N_sub_web
    N_root_kaxcam --> N_sub_root_files
    N_root_kaxcam --> N_sub_scripts
    N_root_kaxcam --> N_sub_tools
    N_root_kaxcam --> N_sub_v4l2
    N_root_kaxcam --> N_sub_output
    N_root_kaxcam --> N_sub_hub
    N_root_kaxcam --> N_sub_server
    N_root_kaxcam --> N_sub_adb
    N_root_kaxcam --> N_sub_cmd
```

## 2. Matriz de Rastreabilidade Bidirecional (`REQM / CM`)

| Requisito (`@REQ-*`) | Nó do Organograma | Camada | `write_globs` Autorizados | Estado CMMI | Testes |
|---|---|---|---|---|---|
| `@REQ-ROOT-001` | `root-kaxcam` | `domain` | `**` | `PlannedAndLocked` | `green` |
| `@REQ-001` | `sub-docs` | `domain` | `docs/**` | `PlannedAndLocked` | `green` |
| `-` | `sub-ws` | `domain` | `internal/ws/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-config` | `domain` | `internal/config/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-tlscert` | `domain` | `internal/tlscert/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-auth` | `domain` | `internal/auth/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-h264` | `domain` | `internal/h264/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-ivf` | `domain` | `internal/ivf/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-pipeline` | `domain` | `internal/pipeline/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-web` | `domain` | `web/**` | `PlannedAndLocked` | `untested` |
| `@REQ-002` | `sub-root-files` | `domain` | `*` | `PlannedAndLocked` | `green` |
| `@REQ-003` | `sub-scripts` | `domain` | `scripts/**` | `PlannedAndLocked` | `green` |
| `@REQ-004` | `sub-tools` | `domain` | `tools/**` | `PlannedAndLocked` | `green` |
| `-` | `sub-v4l2` | `domain` | `internal/v4l2/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-output` | `domain` | `internal/output/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-hub` | `domain` | `internal/hub/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-server` | `domain` | `internal/server/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-adb` | `domain` | `internal/adb/**` | `PlannedAndLocked` | `untested` |
| `-` | `sub-cmd` | `domain` | `cmd/**` | `PlannedAndLocked` | `untested` |
