# Developer Knowledge MCP Tool Usage

In `kais`, the Developer Knowledge Remote MCP server (`https://developerknowledge.googleapis.com/mcp`) exposes read-only tools prefixed with `devknowledge_`.

## Available Tools

1. **`devknowledge_search_documents`**
   - Accepts a concise keyword `query` string (use 2–5 focused keywords rather than full sentences).
   - Returns matching documentation chunks containing syntax, code blocks, IAM permissions, or CLI flags along with each chunk's `content` and `parent` URI.

2. **`devknowledge_answer_query`**
   - Accepts a natural-language `query` question and returns server-side RAG synthesis with source citations.
   - Has stricter quota than document search: if `devknowledge_answer_query` returns `HTTP 429` or `RESOURCE_EXHAUSTED`, immediately fall back to `devknowledge_search_documents` with 2–5 focused keywords.

3. **`devknowledge_get_documents`**
   - Retrieves full Markdown documentation pages.
   - Pass `names: ["documents/{uri_without_scheme}"]`.
   - Example: for `https://docs.cloud.google.com/run/docs/overview/what-is-cloud-run`, pass `names: ["documents/docs.cloud.google.com/run/docs/overview/what-is-cloud-run"]`.
