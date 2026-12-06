---
name: retrieving-developer-knowledge
license: Apache-2.0
metadata:
  version: "1.0.3"
  publisher: google
  category: CloudInfrastructureAndServices
  upstream: "https://github.com/google/skills/tree/main/skills/developers/retrieving-developer-knowledge"
description: >-
  Searches, retrieves, and synthesizes official Google developer documentation across Google Cloud,
  AI/Gemini, Android, Chrome, Web, Flutter, Go, Firebase, and other Google developer platforms via
  devknowledge_* MCP tools. Use when checking Cloud CLI flags, API syntax, IAM permissions, official
  documentation, or architectural overviews. Don't use for live cluster state or non-Google docs.
---

# Google Developer Knowledge

Adapted from Google's Apache-2.0 `retrieving-developer-knowledge` skill for `kais` Kopilot via the read-only Developer Knowledge MCP toolset (`devknowledge_*`).

## Workflow

1. **Direct MCP Retrieval**: Execute documentation lookups directly using the mounted `devknowledge_*` MCP tools:
   - Call `devknowledge_answer_query` for conceptual guides, architectural comparisons, product overviews, and multi-step workflows.
   - Call `devknowledge_search_documents` for exact Cloud CLI flags, API syntax, parameter names, and IAM permissions (`service.resource.verb`) using 2–5 focused keywords (for example, `cloud run filestore nfs mount`).
   - Call `devknowledge_get_documents` when full page content is needed after finding a document URI, passing `names: ["documents/{uri_without_scheme}"]`.
   - Use [MCP Usage & Tool Details](references/mcp-usage.md) and [Supported Domains & Scoping](references/supported-domains.md) when you need exact parameter formatting or corpus coverage.
2. **Confirm the Lookup Succeeded Before Answering**:
   - `PERMISSION_DENIED`, `UNAUTHENTICATED`, HTTP 401/403, an empty result set, or any error payload is a failed lookup. Do not answer as though retrieval succeeded.
   - **Rate Limits (`HTTP 429` / `RESOURCE_EXHAUSTED`)**: Generative QA quota on `devknowledge_answer_query` is limited. On HTTP 429 or `RESOURCE_EXHAUSTED`, immediately retry using `devknowledge_search_documents` with 2–5 focused keywords rather than answering from ungrounded memory.
   - **Persistent Failures**: If Developer Knowledge MCP calls fail or return empty results, state plainly in your response that Developer Knowledge could not be reached and do not present memorized defaults as retrieved official documentation.
3. **Complete & Grounded Output**: Treat retrieved documentation as authoritative over memorized defaults. Provide complete, self-contained solutions (commands with required flags and placeholders such as `PROJECT_ID`, `SERVICE_NAME`, and `REGION`, YAML/JSON snippets, or code examples) directly in your response.

## References

- [MCP Usage & Tool Details](references/mcp-usage.md)
- [Supported Domains & Scoping](references/supported-domains.md)
