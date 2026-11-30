const pending = new Map();
const port = globalThis.__multicaPluginBridgePortV2;
let seq = 0;

if (!(port instanceof MessagePort)) throw new Error("Multica surface bridge unavailable");
delete globalThis.__multicaPluginBridgePortV2;

let issueId = "";
let snap = null;
let tab = "sop"; // sop | versions | checks | knowledge
let notice = null; // { text, err }
let busy = false;
let dirtyDraft = null; // { type, text }

port.onmessage = (msg) => {
  const payload = msg.data;
  if (payload?.kind === "theme") {
    for (const [k, v] of Object.entries(payload.theme ?? {})) {
      document.documentElement.style.setProperty(k, v);
    }
    return;
  }
  if (payload?.kind === "init_tab" && ["sop", "versions", "checks", "knowledge"].includes(payload.tab)) {
    tab = payload.tab;
    if (snap) render();
    return;
  }
  const entry = pending.get(payload?.id);
  if (!entry) return;
  pending.delete(payload.id);
  if (payload.ok) entry.resolve(payload.data);
  else entry.reject(new Error(payload.error));
};
port.start();

function call(method, path, body) {
  const id = `m${++seq}`;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    port.postMessage({ id, kind: "action", method, path, body });
  });
}

function resize() {
  requestAnimationFrame(() => {
    port.postMessage({ id: `rz${Date.now()}`, kind: "ui.resize", height: Math.min(Math.max(460, document.body.scrollHeight + 20), 760) });
  });
}

async function invokeHook(hookKey, input) {
  const res = await call("POST", `/hooks/${encodeURIComponent(hookKey)}`, { trigger: "ui", input });
  if (res?.status !== "ok") throw new Error(res?.error ?? "请求失败");
  return res.output;
}

const esc = (s) =>
  String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

const style = document.createElement("style");
style.textContent = `
  :root { --ap-green: #16a34a; --ap-amber: #d97706; --ap-red: var(--destructive, #dc2626); }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: var(--font-sans, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif); font-size: 13px; line-height: 1.5; color: var(--foreground, #111827); }
  .m-wrap { padding: 4px 2px 14px; display: flex; flex-direction: column; gap: 12px; }
  .m-tabs { display: flex; gap: 6px; border-bottom: 1px solid var(--border, #e5e7eb); padding-bottom: 8px; flex-wrap: wrap; }
  .m-tab { padding: 5px 12px; border-radius: 6px; border: 1px solid transparent; background: transparent; color: var(--muted-foreground, #6b7280); cursor: pointer; font-size: 12.5px; font-weight: 500; }
  .m-tab.active { background: color-mix(in srgb, var(--primary, #111) 10%, var(--background, transparent)); color: var(--foreground, #111); border-color: var(--border, #d1d5db); }
  .m-card { border: 1px solid var(--border, #e5e7eb); border-radius: 8px; padding: 12px 14px; background: color-mix(in srgb, var(--muted, #f3f4f6) 24%, var(--background, transparent)); }
  .m-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
  .m-title { font-weight: 600; font-size: 13.5px; }
  .m-muted { font-size: 12px; color: var(--muted-foreground, #6b7280); }
  .m-badge { display: inline-flex; align-items: center; gap: 4px; padding: 2px 8px; border-radius: 999px; font-size: 11px; font-weight: 600; white-space: nowrap; }
  .m-badge.green { background: color-mix(in srgb, var(--ap-green) 14%, transparent); color: var(--ap-green); }
  .m-badge.solid-green { background: var(--ap-green); color: #fff; }
  .m-badge.red { background: color-mix(in srgb, var(--ap-red) 14%, transparent); color: var(--ap-red); }
  .m-badge.amber { background: color-mix(in srgb, var(--ap-amber) 16%, transparent); color: var(--ap-amber); }
  .m-badge.gray { background: color-mix(in srgb, var(--muted-foreground, #6b7280) 14%, transparent); color: var(--muted-foreground, #6b7280); }
  .m-btn { padding: 6px 12px; border-radius: 6px; border: 1px solid var(--border, #d1d5db); background: var(--background, transparent); color: var(--foreground, inherit); cursor: pointer; font-size: 12px; font-weight: 500; }
  .m-btn:disabled { opacity: .5; cursor: not-allowed; }
  .m-btn.primary { background: var(--primary, #111827); color: var(--primary-foreground, #fff); border-color: transparent; }
  .m-btn.green { background: var(--ap-green); color: #fff; border-color: transparent; }
  .m-btn.danger { background: var(--ap-red); color: #fff; border-color: transparent; }
  .m-btn.sm { padding: 3px 8px; font-size: 11.5px; }
  .m-textarea, .m-input { width: 100%; padding: 7px 9px; border-radius: 6px; border: 1px solid var(--border, #d1d5db); background: var(--background, transparent); color: var(--foreground, inherit); font-family: inherit; font-size: 12.5px; }
  .m-pre { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 11.5px; background: color-mix(in srgb, var(--muted, #f3f4f6) 50%, var(--background, transparent)); padding: 10px; border-radius: 6px; overflow-x: auto; white-space: pre-wrap; max-height: 280px; overflow-y: auto; margin: 6px 0 0; }
  .diff-add { color: var(--ap-green); }
  .diff-del { color: var(--ap-red); }
  .m-check-row { display: flex; align-items: flex-start; gap: 8px; padding: 6px 0; border-bottom: 1px solid var(--border, #e5e7eb); }
  .m-check-row:last-child { border-bottom: 0; }
  .m-sop-stage { padding: 10px 0; border-bottom: 1px solid var(--border, #e5e7eb); }
  .m-sop-stage:last-child { border-bottom: 0; }
  .m-sop-opt { border: 1px solid var(--border, #e5e7eb); border-radius: 7px; padding: 8px 10px; margin-top: 6px; background: var(--background, transparent); }
  .m-sop-opt.active { border-color: var(--ap-green); background: color-mix(in srgb, var(--ap-green) 5%, var(--background, transparent)); }
  .m-notice { font-size: 12px; padding: 7px 10px; border-radius: 6px; background: color-mix(in srgb, var(--ap-green) 12%, transparent); color: var(--ap-green); }
  .m-notice.err { background: color-mix(in srgb, var(--ap-red) 12%, transparent); color: var(--ap-red); }
  details > summary { cursor: pointer; font-size: 12px; color: var(--muted-foreground, #6b7280); user-select: none; margin-top: 6px; }
`;
document.head.appendChild(style);

const root = document.getElementById("root");

const STAGE_ORDER = [
  { key: "clarify", label: "阶段 1 · 需求澄清" },
  { key: "tech_plan", label: "阶段 2 · 技术方案" },
  { key: "coding", label: "阶段 3 · 编码交付" },
  { key: "auto_check", label: "阶段 4 · 确定性检查" },
  { key: "review_accept", label: "阶段 5 · 人工验收（人工环节，无 SOP）", humanOnly: true },
];

function unifiedDiff(oldText, newText) {
  const a = String(oldText || "").split("\n");
  const b = String(newText || "").split("\n");
  const aSet = new Set(a);
  const bSet = new Set(b);
  const out = [];
  for (const line of a) {
    if (!bSet.has(line) && line.trim() !== "") out.push({ cls: "diff-del", text: "- " + line });
  }
  for (const line of b) {
    if (!aSet.has(line) && line.trim() !== "") out.push({ cls: "diff-add", text: "+ " + line });
    else if (line.trim() !== "") out.push({ cls: "", text: "  " + line });
  }
  return out;
}

function renderSOPTab() {
  const { issue, gate, availableSops = {} } = snap;
  const activeSop = gate.activeSop;
  const checklist = gate.activeSopChecklist || [];

  const currentCard = activeSop ? `
    <div class="m-card">
      <div class="m-row">
        <div>
          <span class="m-badge green">当前阶段生效 SOP</span>
          <span class="m-title" style="margin-left:6px;">${esc(activeSop.name)}</span>
        </div>
        <span class="m-muted">阶段：${esc(gate.stageLabel)} · Skill: <code>${esc(activeSop.skillSlug)}</code></span>
      </div>
      <div class="m-muted" style="margin-top:4px;">${esc(activeSop.summary)}</div>
      <div style="margin-top:10px;font-weight:600;font-size:12px;">逐条检查点执行证据（无证据显示「未自证」，不虚标通过）</div>
      <div style="margin-top:4px;">
        ${checklist.map((c) => `
          <div class="m-check-row">
            <span class="m-badge ${c.evidenced ? "green" : "gray"}">${c.evidenced ? "✓ 已自证" : "○ 未自证"}</span>
            <div style="flex:1;">
              <div>${esc(c.item)}</div>
              ${c.evidence ? `<div class="m-muted">证据：${esc(c.evidence)}</div>` : ""}
            </div>
          </div>
        `).join("")}
      </div>
      <details>
        <summary>展开本 SOP 完整约束条款（${(activeSop.rules || []).length} 条）</summary>
        <ul style="margin:6px 0 0;padding-left:18px;font-size:12px;">
          ${(activeSop.rules || []).map((r) => `<li>${esc(r)}</li>`).join("")}
        </ul>
      </details>
    </div>
  ` : `
    <div class="m-card">
      <div class="m-title">当前阶段：${esc(gate.stageLabel)} — 人工环节，无 SOP</div>
      <div class="m-muted" style="margin-top:4px;">人工决策环节无需机器 SOP；请直接核对确定性检查报告与体验入口后拍板。</div>
    </div>
  `;

  const catalogCard = `
    <div class="m-card">
      <div class="m-row">
        <div class="m-title">全阶段 SOP 目录（当前系统有哪些 SOP & 本单选用哪条）</div>
        <span class="m-muted">同步落盘在左侧 <strong>Skills</strong> 页面可在线编辑</span>
      </div>
      ${STAGE_ORDER.map((st) => {
        if (st.humanOnly) {
          return `<div class="m-sop-stage"><div style="font-weight:600;font-size:12.5px;">${esc(st.label)}</div></div>`;
        }
        const list = availableSops[st.key] || [];
        const selectedId = (issue.stageSops && issue.stageSops[st.key]) || list[0]?.id || "";
        return `
          <div class="m-sop-stage">
            <div style="font-weight:600;font-size:12.5px;">${esc(st.label)}（${list.length} 套可选）</div>
            ${list.map((s) => {
              const active = s.id === selectedId;
              return `
                <div class="m-sop-opt ${active ? "active" : ""}">
                  <div class="m-row">
                    <div>
                      <strong>${esc(s.name)}</strong>
                      ${active ? `<span class="m-badge green" style="margin-left:6px;">本单生效中</span>` : ""}
                      <span class="m-muted" style="margin-left:6px;">Skill: <code>${esc(s.skillSlug)}</code></span>
                    </div>
                    ${active ? "" : `<button class="m-btn sm" data-switch-stage="${esc(st.key)}" data-switch-sop="${esc(s.id)}" ${busy ? "disabled" : ""}>本单改用此 SOP</button>`}
                  </div>
                  <div class="m-muted" style="margin-top:3px;">${esc(s.summary)}</div>
                  <details>
                    <summary>查看条款与检查点（${(s.rules || []).length} 条规则 / ${(s.checklist || []).length} 项清单）</summary>
                    <ul style="margin:5px 0 0;padding-left:18px;font-size:12px;">
                      ${(s.rules || []).map((r) => `<li>${esc(r)}</li>`).join("")}
                    </ul>
                  </details>
                </div>
              `;
            }).join("")}
          </div>
        `;
      }).join("")}
    </div>
  `;

  return currentCard + catalogCard;
}

function renderVersionsTab() {
  const { gate, pendingPrdDraft, pendingTechPlanDraft, prdVersions = [], techPlanVersions = [] } = snap;
  const stage = gate.stage;
  const activeType = stage === "tech_plan" ? "tech_plan" : "prd";
  const activeDraft = activeType === "tech_plan" ? pendingTechPlanDraft : pendingPrdDraft;
  const typeLabel = activeType === "tech_plan" ? "技术方案" : "PRD";
  const currentDraftText = (dirtyDraft && dirtyDraft.type === activeType) ? dirtyDraft.text : (activeDraft?.content || "");

  const draftCard = `
    <div class="m-card">
      <div class="m-row">
        <div>
          <span class="m-title">当前待冻结 ${typeLabel} 草案</span>
          ${activeDraft ? `<span class="m-badge ${activeDraft.source === "auto_comment" ? "amber" : "green"}" style="margin-left:6px;">${activeDraft.source === "auto_comment" ? "从评论自动提取，请核对" : "Agent 提交草案"}</span>` : `<span class="m-badge gray" style="margin-left:6px;">暂无草案</span>`}
        </div>
        <div style="display:flex;gap:6px;">
          <button id="mFreezeDraftBtn" class="m-btn primary" ${busy ? "disabled" : ""}>确认冻结 ${typeLabel} 并推进下阶段 →</button>
        </div>
      </div>
      <textarea id="mDraftEditor" class="m-textarea" rows="8" style="margin-top:8px;" placeholder="等待 Agent 产出，或在此微调 / 手工粘贴 ${typeLabel} 正文后点击冻结…">${esc(currentDraftText)}</textarea>
      <div class="m-muted" style="margin-top:4px;">直接点右上角按钮即可将上方正文冻结为不可变版本并自动推进工作流；无需重复手输摘要。</div>
    </div>
  `;

  const prdDiff = prdVersions.length >= 2 ? unifiedDiff(prdVersions[1].content, prdVersions[0].content) : [];
  const planDiff = techPlanVersions.length >= 2 ? unifiedDiff(techPlanVersions[1].content, techPlanVersions[0].content) : [];

  const historyCard = `
    <div class="m-card">
      <div class="m-title">已冻结 PRD 版本（${prdVersions.length} 版）</div>
      ${prdVersions.length === 0 ? `<div class="m-muted" style="margin-top:4px;">尚未冻结 PRD。</div>` : prdVersions.map((v) => `
        <details style="padding:6px 0;border-bottom:1px solid var(--border,#e5e7eb);">
          <summary><strong>PRD v${esc(v.version)}</strong> <code>${esc(v.contentHash)}</code> — ${esc(v.summary)}</summary>
          <pre class="m-pre">${esc(v.content)}</pre>
        </details>
      `).join("")}
      ${prdDiff.length > 0 ? `
        <div style="margin-top:10px;font-weight:600;font-size:12px;">PRD v${prdVersions[1].version} → v${prdVersions[0].version} 统一 Diff</div>
        <pre class="m-pre">${prdDiff.map((l) => `<div class="${l.cls}">${esc(l.text)}</div>`).join("")}</pre>
      ` : ""}
    </div>
    <div class="m-card">
      <div class="m-title">已冻结技术方案版本（${techPlanVersions.length} 版）</div>
      ${techPlanVersions.length === 0 ? `<div class="m-muted" style="margin-top:4px;">尚未冻结技术方案。</div>` : techPlanVersions.map((v) => `
        <details style="padding:6px 0;border-bottom:1px solid var(--border,#e5e7eb);">
          <summary><strong>方案 v${esc(v.version)}</strong>（绑 PRD v${esc(v.boundPrdVersion)}）${v.stale ? ` <span class="m-badge amber">已过期</span>` : ""} — ${esc(v.summary)}</summary>
          <pre class="m-pre">${esc(v.content)}</pre>
        </details>
      `).join("")}
      ${planDiff.length > 0 ? `
        <div style="margin-top:10px;font-weight:600;font-size:12px;">方案 v${techPlanVersions[1].version} → v${techPlanVersions[0].version} 统一 Diff</div>
        <pre class="m-pre">${planDiff.map((l) => `<div class="${l.cls}">${esc(l.text)}</div>`).join("")}</pre>
      ` : ""}
    </div>
  `;

  return draftCard + historyCard;
}

function renderChecksTab() {
  const { gate, runs = [], receipts = [] } = snap;
  const latestRun = runs[0];
  const hint = gate.verifyHint;
  const badgeCls = gate.status === "ready_to_close" ? "solid-green" : gate.status === "awaiting_acceptance" ? "green" : gate.status === "needs_fix" ? "red" : "amber";

  const topCard = `
    <div class="m-card">
      <div class="m-row">
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
          <span class="m-badge ${badgeCls}">${esc(gate.statusLabel)}</span>
          ${gate.stale ? `<span class="m-badge amber">已过期</span>` : ""}
          <span class="m-muted">PRD v${esc(gate.prdVersion)} · 方案 v${esc(gate.techPlanVersion)} · 快照 ${esc(gate.currentCommitShort || "-")}</span>
        </div>
        <div style="display:flex;gap:6px;">
          <button id="mReverifyBtn" class="m-btn" ${busy ? "disabled" : ""}>↻ 重新检查</button>
          ${gate.status === "needs_fix" ? `<button id="mReturnCodingBtn" class="m-btn danger" ${busy ? "disabled" : ""}>↩ 退回编码修复</button>` : ""}
          ${gate.status === "awaiting_acceptance" && !gate.stale ? `<button id="mAcceptCloseBtn" class="m-btn green" ${busy ? "disabled" : ""}>✓ 验收通过并关单</button>` : ""}
        </div>
      </div>

      ${(gate.blockReasons || []).length > 0 ? `
        <ul style="margin:10px 0 0;padding-left:18px;color:var(--ap-red);font-size:12.5px;">
          ${gate.blockReasons.map((b) => `<li>${esc(b)}</li>`).join("")}
        </ul>
      ` : `<div style="margin-top:8px;color:var(--ap-green);font-weight:500;">确定性检查与业务验收全部齐备。</div>`}

      ${hint ? `
        <div style="margin-top:10px;padding-top:10px;border-top:1px solid var(--border,#e5e7eb);font-size:12px;">
          <div style="font-weight:600;margin-bottom:4px;">可体验与本地核验入口（本单专属隔离 Worktree）</div>
          <div class="m-muted">目录：<code>${esc(hint.repoPath)}</code>（基线 <code>${esc(hint.baseRef || "HEAD")}</code>）</div>
          ${hint.testCommand ? `<div class="m-muted">验测命令：<code>cd ${esc(hint.repoPath)} && ${esc(hint.testCommand)}</code></div>` : ""}
          ${(hint.changedFiles || []).length > 0 ? `<div class="m-muted">变更文件（${hint.changedFiles.length}）：${hint.changedFiles.map((f) => `<code>${esc(f)}</code>`).join(" · ")}</div>` : ""}
        </div>
      ` : ""}
    </div>
  `;

  const reportCard = latestRun ? `
    <div class="m-card">
      <div class="m-row">
        <div class="m-title">最新确定性检查报告（${esc(latestRun.id)}）</div>
        <span class="m-badge ${latestRun.status === "passed" ? "green" : latestRun.status === "failed" ? "red" : "amber"}">${esc(latestRun.status)}</span>
      </div>
      ${latestRun.checkerReport?.diffFindings?.length ? `
        <div style="margin-top:8px;color:var(--ap-red);font-size:12.5px;">
          <strong>阻断红线命中（置顶）：</strong>
          ${latestRun.checkerReport.diffFindings.map((f) => `<div>[${esc(f.ruleId)}] ${esc(f.ruleName)} — <code>${esc(f.file)}:${esc(f.line)}</code></div>`).join("")}
        </div>
      ` : `<div class="m-muted" style="margin-top:6px;">增量静态红线：0 阻断项。</div>`}
      ${(latestRun.checkerReport?.commandResults || []).map((c) => `
        <details ${!c.passed ? "open" : ""} style="margin-top:6px;">
          <summary>
            <span class="m-badge ${c.passed ? "green" : "red"}">${c.passed ? "通过" : "失败"}</span>
            <strong style="margin-left:6px;">${esc(c.name)}</strong> <code>${esc(c.command)}</code>
          </summary>
          <pre class="m-pre">${esc(c.output || "(无输出)")}</pre>
        </details>
      `).join("")}
      ${latestRun.diffSnippet ? `
        <details style="margin-top:8px;">
          <summary>展开本次统一代码 Diff（${(latestRun.checkerReport?.changedFiles || []).length} 个文件）</summary>
          <pre class="m-pre">${latestRun.diffSnippet.split("\n").map((l) => {
            const cls = l.startsWith("+") && !l.startsWith("+++") ? "diff-add" : l.startsWith("-") && !l.startsWith("---") ? "diff-del" : "";
            return `<div class="${cls}">${esc(l)}</div>`;
          }).join("")}</pre>
        </details>
      ` : ""}
    </div>
  ` : `<div class="m-card m-muted">尚无确定性检查记录。将工单移入「确定性检查」列即可自动运行。</div>`;

  const receiptCard = receipts.length > 0 ? `
    <div class="m-card">
      <div class="m-title">交付回执历史（${receipts.length} 条）</div>
      ${receipts.map((r, idx) => `
        <div style="padding:6px 0;border-bottom:1px solid var(--border,#e5e7eb);font-size:12px;">
          <strong>${esc(r.id)}</strong> · PRD v${esc(r.prdVersion)} / 方案 v${esc(r.techPlanVersion)}
          <span class="m-badge ${r.stale || idx > 0 ? "amber" : r.accepted ? "solid-green" : r.verdict === "pass" ? "green" : "red"}" style="margin-left:6px;">
            ${r.stale ? "已过期" : idx > 0 ? "历史旧版" : r.accepted ? "已验收" : r.verdict === "pass" ? "待验收" : "未通过"}
          </span>
          <div class="m-muted">${esc(r.staleReason || r.rejectReason || r.summary)}</div>
        </div>
      `).join("")}
    </div>
  ` : "";

  return topCard + reportCard + receiptCard;
}

function renderKnowledgeTab() {
  const { knowledgeCandidates = [], matchedKnowledge = [], activeKnowledgeCount = 0 } = snap;
  return `
    <div class="m-card">
      <div class="m-row">
        <div class="m-title">待审核知识候选（${knowledgeCandidates.length} 条）</div>
        <span class="m-muted">当前知识库有效条目：${activeKnowledgeCount} 条</span>
      </div>
      ${knowledgeCandidates.length === 0 ? `<div class="m-muted" style="margin-top:6px;">暂无待审核候选。每次确定性检查拦截或验收退回会自动提炼候选供审核。</div>` : knowledgeCandidates.map((k) => `
        <div style="padding:8px 0;border-bottom:1px solid var(--border,#e5e7eb);">
          <div class="m-row">
            <strong>${esc(k.title)}</strong>
            <div style="display:flex;gap:6px;">
              <button class="m-btn sm green" data-know-act="adopt" data-know-id="${esc(k.id)}" ${busy ? "disabled" : ""}>✓ 采纳入库</button>
              <button class="m-btn sm" data-know-act="dismiss" data-know-id="${esc(k.id)}" ${busy ? "disabled" : ""}>忽略</button>
            </div>
          </div>
          <div class="m-muted" style="margin-top:3px;">${esc(k.content)}</div>
        </div>
      `).join("")}
    </div>
    <div class="m-card">
      <div class="m-title">本工单按需命中的团队知识（${matchedKnowledge.length} 条）</div>
      ${matchedKnowledge.length === 0 ? `<div class="m-muted" style="margin-top:6px;">未命中历史避坑，当前保持静音不浪费上下文。</div>` : matchedKnowledge.map((k) => `
        <div style="padding:7px 0;border-bottom:1px solid var(--border,#e5e7eb);">
          <strong>${esc(k.title)}</strong> <span class="m-badge gray">${esc(k.kind)}</span>
          <div class="m-muted" style="margin-top:2px;">${esc(k.content)}</div>
        </div>
      `).join("")}
    </div>
  `;
}

function render() {
  if (!snap) {
    root.innerHTML = `<div class="m-wrap"><div class="m-card m-muted">正在加载治理详情…</div></div>`;
    resize();
    return;
  }
  const candCount = (snap.knowledgeCandidates || []).length;
  let body = "";
  if (tab === "sop") body = renderSOPTab();
  else if (tab === "versions") body = renderVersionsTab();
  else if (tab === "checks") body = renderChecksTab();
  else body = renderKnowledgeTab();

  root.innerHTML = `
    <div class="m-wrap">
      <div class="m-tabs">
        <button class="m-tab ${tab === "sop" ? "active" : ""}" data-tab="sop">SOP 与执行清单</button>
        <button class="m-tab ${tab === "versions" ? "active" : ""}" data-tab="versions">草案与版本 Diff</button>
        <button class="m-tab ${tab === "checks" ? "active" : ""}" data-tab="checks">确定性检查与验收</button>
        <button class="m-tab ${tab === "knowledge" ? "active" : ""}" data-tab="knowledge">知识飞轮${candCount > 0 ? ` (${candCount})` : ""}</button>
      </div>
      ${notice ? `<div class="m-notice ${notice.err ? "err" : ""}">${esc(notice.text)}</div>` : ""}
      ${body}
    </div>
  `;
  resize();

  root.querySelectorAll("[data-tab]").forEach((btn) => {
    btn.addEventListener("click", () => {
      tab = btn.getAttribute("data-tab");
      notice = null;
      render();
    });
  });

  root.querySelectorAll("[data-switch-sop]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const stage = btn.getAttribute("data-switch-stage");
      const sopId = btn.getAttribute("data-switch-sop");
      void runBusy(async () => {
        await invokeHook("set_stage_sop", { issue_id: issueId, stage, sop_id: sopId });
        notice = { text: "已切换该阶段生效 SOP" };
        await load();
      });
    });
  });

  const editor = document.getElementById("mDraftEditor");
  editor?.addEventListener("input", () => {
    const activeType = snap.gate.stage === "tech_plan" ? "tech_plan" : "prd";
    dirtyDraft = { type: activeType, text: editor.value };
  });

  document.getElementById("mFreezeDraftBtn")?.addEventListener("click", () => {
    const activeType = snap.gate.stage === "tech_plan" ? "tech_plan" : "prd";
    const text = (document.getElementById("mDraftEditor")?.value || "").trim();
    const expectedHash = activeType === "tech_plan"
      ? (snap.pendingTechPlanDraft?.contentHash || "")
      : (snap.pendingPrdDraft?.contentHash || "");
    void runBusy(async () => {
      const r = await invokeHook("freeze_artifact", {
        issue_id: issueId,
        artifact_type: activeType,
        content: text,
        expected_draft_hash: text ? "" : expectedHash,
        advance: true,
      });
      dirtyDraft = null;
      notice = { text: `✓ 已冻结 ${activeType === "tech_plan" ? "技术方案" : "PRD"} v${r.artifact?.version}${r.transitionedTo ? "，并自动推进至下一阶段" : ""}` };
      await load();
    });
  });

  document.getElementById("mReverifyBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      await invokeHook("trigger_verification", { issue_id: issueId });
      notice = { text: "已重新启动确定性检查" };
      await load();
    });
  });
  document.getElementById("mReturnCodingBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      await invokeHook("return_to_coding", { issue_id: issueId, target_stage: "coding" });
      notice = { text: "已退回编码交付并唤醒编码 Agent 修复" };
      await load();
    });
  });
  document.getElementById("mAcceptCloseBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      const r = await invokeHook("decide_acceptance", { issue_id: issueId, outcome: "accepted", advance: true });
      notice = { text: r.transitioned_to === "done" ? "✓ 已验收通过并自动关单" : "✓ 已验收通过" };
      await load();
    });
  });

  root.querySelectorAll("[data-know-act]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const action = btn.getAttribute("data-know-act");
      const itemId = btn.getAttribute("data-know-id");
      void runBusy(async () => {
        await invokeHook("manage_knowledge", { action, item_id: itemId });
        notice = { text: action === "adopt" ? "✓ 已采纳进入团队有效知识库" : "已忽略该候选条目" };
        await load();
      });
    });
  });
}

async function runBusy(fn) {
  busy = true;
  render();
  try {
    await fn();
  } catch (err) {
    notice = { text: err.message || String(err), err: true };
  } finally {
    busy = false;
    render();
  }
}

async function load() {
  if (!issueId) {
    const ctx = await call("GET", "/context");
    issueId = ctx?.issue?.id || "";
  }
  snap = await invokeHook("get_governance_status", { issue_id: issueId });
  render();
}

void load();
