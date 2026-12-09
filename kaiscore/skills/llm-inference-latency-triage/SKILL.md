---
name: llm-inference-latency-triage
description: Diagnose LLM inference TTFT/TPOT/ITL latency spikes, KV-cache saturation, request preemptions across vLLM/vLLM-TPU/SGLang/JetStream/Triton/NIM, InferencePool/InferenceModel EPP routing issues, and LeaderWorkerSet multi-node serving faults.
---

# LLM Inference Latency & KV-Cache Saturation Triage Runbook

## When to use
- Use when LLM serving endpoints suffer elevated TTFT, TPOT, or ITL tail latency, KV-cache exhaustion, request queue/preemption storms, `InferencePool` zero-ready or EPP routing failures, or `LeaderWorkerSet` disaggregated serving degradation.

## When NOT to use
- Do not use for offline training failures or GPU/TPU hardware XID/slice faults without inference serving involvement.

## Workflow
1. Call `get_accelerator_signals(namespace=...)` to inspect live LLM serving metrics (`kvCacheUsagePct`, `requestsRunning`, `requestsWaiting`, `preemptionsTotal`, `ttftP95Ms`, `tpotP95Ms`, `itlP95Ms`) alongside backing GPU/TPU utilization. If Tier-B `/metrics` scraping is denied by RBAC, pivot to configured Prometheus MCP (`mcp_*`) PromQL (`vllm:*`, `sglang:*`, `jetstream_*`, `nv_trt_llm_*`).
2. Run `get_cluster_health(namespace=..., analyzers=["ai_workload_runtime","accel_scheduling_queue","accel_hardware_health"])` and `get_workload_perf` to distinguish KV-cache saturation (`>= 80%` warn / `>= 90%` crit) from CPU CFS throttling or probe failures.
3. Audit `InferencePool`, `InferenceModel`, and `LeaderWorkerSet` status via `list_resources` and `get_blast_radius` to verify ready model-server endpoints and healthy Endpoint Picker (`EPP`) routing.
4. Inspect scrubbed model-server logs via `get_pod_logs` for OOM, prefix-cache eviction, or disaggregated prefill/decode disconnect errors (never collect or echo user prompts/completions).
5. Propose replica, concurrency, or KV-cache tuning changes strictly via `propose_resource_patch` (`DryRunAll`) and require explicit HITL confirmation via `apply_resource_patch`.
