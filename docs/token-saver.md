# Token saver

Four token-saving features, on by default where safe:

1. **Caveman mode** (`--caveman` or `ZOT_CAVEMAN=1`): ultra-compact answers, no filler; code/errors stay exact.
2. **Tool-output compaction** (RTK-style, internal): repeated lines deduped (`×N`), blank runs collapsed, long logs middle-cut to ~4000 chars keeping head+tail. Disable with `ZOT_TOKEN_SAVER=0`.
3. **Context-mode**: tool/MCP output over 20000 chars is saved to a sandbox file (`$TMPDIR/zot-token-saver/`) and only a summary (size, lines, head/tail, error lines, path) enters context; the model reads slices on demand.
4. **.zotignore + modular skills**: `.zotignore` is honored alongside `.gitignore`; put heavy dirs (`node_modules/`, `.next/`, `dist/`, `build/`) there to block them from agent scans. Skills stay modular `SKILL.md` files loaded only when relevant.
