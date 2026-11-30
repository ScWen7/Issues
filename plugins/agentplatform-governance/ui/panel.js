const pending = new Map();
const port = globalThis.__multicaPluginBridgePortV2;
let seq = 0;

if (!(port instanceof MessagePort)) throw new Error("Multica surface bridge unavailable");
delete globalThis.__multicaPluginBridgePortV2;

port.onmessage = (msg) => {
  const payload = msg.data;
  if (payload?.kind === "theme") {
    for (const [k, v] of Object.entries(payload.theme ?? {})) {
      document.documentElement.style.setProperty(k, v);
    }
    return;
  }
  if (payload?.kind === "refresh") {
    void refresh(true);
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
  const id = `r${++seq}`;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    port.postMessage({ id, kind: "action", method, path, body });
  });
}

function openModal(tab) {
  const id = `m${++seq}`;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    port.postMessage({ id, kind: "ui.openModal", surfaceKey: "governance_modal", tab });
  });
}

function resize() {
  requestAnimationFrame(() => {
    port.postMessage({ id: `rz${Date.now()}`, kind: "ui.resize", height: Math.ceil(document.body.scrollHeight + 10) });
  });
}

async function invokeHook(hookKey, input) {
  const res = await call("POST", `/hooks/${encodeURIComponent(hookKey)}`, { trigger: "ui", input });
  if (res?.status !== "ok") throw new Error(res?.error ?? "操作失败");
  return res.output;
}

const esc = (s) =>
  String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

const style = document.createElement("style");
style.textContent = `
  :root {
    --ap-green: #16a34a;
    --ap-amber: #d97706;
    --ap-red: var(--destructive, #dc2626);
  }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: var(--font-sans, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif); font-size: 12px; line-height: 1.45; color: var(--foreground, #111827); }
  .ap-wrap { padding: 10px; display: flex; flex-direction: column; gap: 8px; }
  .ap-block { border: 1px solid var(--border, #e5e7eb); border-radius: var(--radius, 8px); padding: 9px 10px; background: color-mix(in srgb, var(--muted, #f3f4f6) 28%, var(--background, transparent)); }
  .ap-row { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .ap-stage-line { font-size: 11.5px; display: flex; align-items: center; gap: 5px; min-width: 0; }
  .ap-stage-name { font-weight: 600; white-space: nowrap; }
  .ap-sop-name { color: var(--muted-foreground, #6b7280); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 11px; }
  .ap-link { background: none; border: 0; padding: 0; color: var(--foreground, #111); text-decoration: underline; text-underline-offset: 2px; cursor: pointer; font-size: 11px; white-space: nowrap; opacity: .8; }
  .ap-link:hover { opacity: 1; }
  .ap-chips { display: flex; flex-wrap: wrap; gap: 5px; margin-top: 6px; }
  .ap-chip { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 10.5px; padding: 1px 6px; border-radius: 5px; border: 1px solid var(--border, #e5e7eb); background: var(--background, transparent); }
  .ap-chip.amber { border-color: color-mix(in srgb, var(--ap-amber) 50%, transparent); color: var(--ap-amber); background: color-mix(in srgb, var(--ap-amber) 10%, transparent); }
  .ap-chip.green { border-color: color-mix(in srgb, var(--ap-green) 50%, transparent); color: var(--ap-green); background: color-mix(in srgb, var(--ap-green) 10%, transparent); }
  .ap-chip.red { border-color: color-mix(in srgb, var(--ap-red) 50%, transparent); color: var(--ap-red); background: color-mix(in srgb, var(--ap-red) 10%, transparent); }
  .ap-preview { font-size: 11.5px; color: var(--foreground, #111); opacity: .9; display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; white-space: pre-wrap; margin: 5px 0 0; }
  .ap-muted { font-size: 11px; color: var(--muted-foreground, #6b7280); }
  .ap-list { margin: 5px 0 0; padding-left: 14px; display: flex; flex-direction: column; gap: 3px; font-size: 11.5px; color: var(--ap-red); }
  .ap-btn { width: 100%; border-radius: 6px; padding: 7px 10px; font-size: 12px; font-weight: 600; cursor: pointer; border: 1px solid var(--border, #d1d5db); background: var(--background, transparent); color: var(--foreground, inherit); transition: opacity .15s; }
  .ap-btn:disabled { opacity: .5; cursor: not-allowed; }
  .ap-btn.primary { background: var(--primary, #111827); color: var(--primary-foreground, #fff); border-color: transparent; }
  .ap-btn.green { background: var(--ap-green); color: #fff; border-color: transparent; }
  .ap-btn.danger { background: var(--ap-red); color: #fff; border-color: transparent; }
  .ap-subhint { text-align: center; font-size: 10.5px; color: var(--muted-foreground, #6b7280); margin-top: 4px; }
  .ap-dot { display: inline-block; width: 6px; height: 6px; border-radius: 999px; background: currentColor; animation: apPulse 1.2s ease-in-out infinite; margin-right: 4px; }
  @keyframes apPulse { 0%,100%{opacity:.3} 50%{opacity:1} }
  .ap-toast { font-size: 11px; padding: 6px 8px; border-radius: 6px; background: color-mix(in srgb, var(--ap-green) 12%, var(--background, transparent)); color: var(--ap-green); }
  .ap-toast.err { background: color-mix(in srgb, var(--ap-red) 12%, var(--background, transparent)); color: var(--ap-red); }
  .ap-input { width: 100%; font-size: 11.5px; padding: 5px 7px; border-radius: 6px; border: 1px solid var(--border, #d1d5db); background: var(--background, transparent); color: var(--foreground, inherit); font-family: inherit; }
  .ap-mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 10.5px; word-break: break-all; opacity: .85; }
`;
document.head.appendChild(style);

const root = document.getElementById("root");
let issueId = "";
let snapshot = null;
let busy = false;
let toast = null;
let showRejectBox = false;
let pollTimer = null;

function formatShortTime(iso) {
  if (!iso) return "";
  try {
    const d = new Date(iso);
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  } catch {
    return "";
  }
}

function render() {
  if (!snapshot) {
    root.innerHTML = `<div class="ap-wrap"><div class="ap-block ap-muted">正在加载治理状态…</div></div>`;
    resize();
    return;
  }

  const { issue, gate, pendingPrdDraft, pendingTechPlanDraft, runs = [], knowledgeCandidates = [] } = snapshot;
  const stage = gate.stage || "clarify";
  const sopText = gate.activeSop ? gate.activeSop.name : "人工环节，无 SOP";
  const checklist = gate.activeSopChecklist || [];
  const evidencedCount = checklist.filter((c) => c.evidenced).length;

  // Block 1: Stage + Current SOP in 1 line + Modal trigger + version chips
  const block1 = `
    <div class="ap-block">
      <div class="ap-row">
        <div class="ap-stage-line" title="${esc(gate.stageLabel)} · ${esc(sopText)}">
          <span class="ap-stage-name">${esc(gate.stageLabel)}</span>
          <span class="ap-sop-name">· ${esc(sopText)}</span>
        </div>
        <button id="apOpenSopBtn" class="ap-link">SOP/详情 ↗</button>
      </div>
      <div class="ap-chips">
        <span class="ap-chip">PRD v${esc(gate.prdVersion)}</span>
        <span class="ap-chip">方案 v${esc(gate.techPlanVersion)}</span>
        ${gate.activeSop && checklist.length > 0 ? `<span class="ap-chip ${evidencedCount === checklist.length ? "green" : ""}">SOP 自证 ${evidencedCount}/${checklist.length}</span>` : ""}
        ${gate.stale ? `<span class="ap-chip amber">⚠ 已过期</span>` : ""}
        ${knowledgeCandidates.length > 0 ? `<button id="apOpenKnowChip" class="ap-chip amber" style="cursor:pointer;">知识候选 ${knowledgeCandidates.length}</button>` : ""}
      </div>
    </div>
  `;

  // Block 2: Context-aware Artifact / Evidence Summary (concise, 3 lines max; full content opens Modal)
  let block2 = "";
  let block3 = "";

  if (stage === "clarify") {
    const draft = pendingPrdDraft;
    const nextV = (gate.prdVersion || 0) + 1;
    if (draft) {
      const srcTag = draft.source === "auto_comment"
        ? `<span class="ap-chip amber">自动提取，请核对</span>`
        : `<span class="ap-chip green">Agent 草案</span>`;
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <div style="display:flex;align-items:center;gap:5px;">
              ${srcTag}
              <span class="ap-muted">${esc(formatShortTime(draft.updatedAt))}</span>
            </div>
            <button id="apOpenDraftBtn" class="ap-link">全文 / 编辑 ↗</button>
          </div>
          <div class="ap-preview">${esc(draft.summary || draft.content)}</div>
        </div>
      `;
      block3 = `
        <div>
          <button id="apFreezePrdBtn" class="ap-btn primary" ${busy ? "disabled" : ""}>冻结 PRD v${nextV} →</button>
          <div class="ap-subhint">无需手输正文 · 下一步：技术方案</div>
        </div>
      `;
    } else {
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-muted">等待需求澄清 Agent 输出 PRD 草案…</span>
            <button id="apRefreshBtn" class="ap-link">刷新</button>
          </div>
        </div>
      `;
      block3 = `
        <div class="ap-row" style="justify-content:center;gap:12px;">
          <button id="apOpenDraftBtn" class="ap-link">在弹窗中手动录入 PRD ↗</button>
        </div>
      `;
    }
  } else if (stage === "tech_plan") {
    const draft = pendingTechPlanDraft;
    const nextV = (gate.techPlanVersion || 0) + 1;
    if (draft) {
      const srcTag = draft.source === "auto_comment"
        ? `<span class="ap-chip amber">自动提取，请核对</span>`
        : `<span class="ap-chip green">Agent 草案</span>`;
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <div style="display:flex;align-items:center;gap:5px;">
              ${srcTag}
              <span class="ap-muted">${esc(formatShortTime(draft.updatedAt))}</span>
            </div>
            <button id="apOpenDraftBtn" class="ap-link">全文 / 编辑 ↗</button>
          </div>
          <div class="ap-preview">${esc(draft.summary || draft.content)}</div>
        </div>
      `;
      block3 = `
        <div>
          <button id="apFreezePlanBtn" class="ap-btn primary" ${busy ? "disabled" : ""}>冻结方案 v${nextV} →</button>
          <div class="ap-subhint">无需手输正文 · 下一步：编码交付</div>
          <div class="ap-row" style="justify-content:center;margin-top:6px;">
            <button id="apReturnClarifyBtn" class="ap-link" ${busy ? "disabled" : ""}>↩ 退回需求澄清</button>
          </div>
        </div>
      `;
    } else {
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-muted">等待技术方案 Agent 输出方案草案…</span>
            <button id="apRefreshBtn" class="ap-link">刷新</button>
          </div>
        </div>
      `;
      block3 = `
        <div class="ap-row" style="justify-content:center;gap:12px;">
          <button id="apOpenDraftBtn" class="ap-link">手动录入方案 ↗</button>
          <button id="apReturnClarifyBtn" class="ap-link" ${busy ? "disabled" : ""}>↩ 退回澄清</button>
        </div>
      `;
    }
  } else if (stage === "coding") {
    const hint = gate.verifyHint;
    const changedCnt = hint?.changedFiles?.length ?? 0;
    const shortDir = (hint?.repoPath || "").split("/").slice(-2).join("/");
    block2 = `
      <div class="ap-block">
        <div class="ap-row">
          <span class="ap-muted">专属隔离 Worktree</span>
          <button id="apRefreshBtn" class="ap-link">刷新</button>
        </div>
        <div class="ap-mono" style="margin-top:3px;">${esc(shortDir || "未配置")}</div>
        <div class="ap-muted" style="margin-top:4px;">当前改动 ${changedCnt} 个文件 · 完成后移入「确定性检查」列</div>
      </div>
    `;
    block3 = `
      <div class="ap-row" style="justify-content:center;gap:12px;">
        <button id="apOpenSopBtn2" class="ap-link">查看编码 SOP 清单 ↗</button>
        <button id="apOpenVerBtn" class="ap-link">查看冻结 PRD/方案 ↗</button>
      </div>
    `;
  } else if (stage === "auto_check") {
    const latestRun = runs[0];
    if (gate.status === "verifying") {
      block2 = `
        <div class="ap-block">
          <div style="font-weight:600;"><span class="ap-dot"></span>正在运行确定性检查…</div>
          <div class="ap-muted" style="margin-top:4px;">执行增量 git diff 红线扫描与仓库定向单测，完成后自动更新。</div>
        </div>
      `;
      block3 = `<button class="ap-btn primary" disabled>确定性检查运行中…</button>`;
    } else if (gate.status === "needs_fix" || (latestRun && latestRun.status === "failed")) {
      const blockers = (gate.blockReasons || []).slice(0, 3);
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-chip red">✕ 确定性检查未通过</span>
            <button id="apOpenChecksBtn" class="ap-link">报告 / Diff ↗</button>
          </div>
          <ul class="ap-list">
            ${blockers.map((b) => `<li>${esc(b)}</li>`).join("")}
          </ul>
          <div class="ap-muted" style="margin-top:5px;">已停留在当前列，确认原因后手动点击退回修复。</div>
        </div>
      `;
      block3 = `
        <div>
          <button id="apReturnCodingBtn" class="ap-btn danger" ${busy ? "disabled" : ""}>↩ 退回编码修复</button>
          <div class="ap-row" style="justify-content:center;margin-top:6px;gap:12px;">
            <button id="apReverifyBtn" class="ap-link" ${busy ? "disabled" : ""}>↻ 重新检查</button>
            <button id="apOpenChecksBtn2" class="ap-link">查看完整报告 ↗</button>
          </div>
        </div>
      `;
    } else {
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-chip green">✓ ${esc(gate.statusLabel)}</span>
            <button id="apOpenChecksBtn" class="ap-link">查看报告 ↗</button>
          </div>
          <div class="ap-muted" style="margin-top:4px;">${esc(latestRun?.summary || "等待触发确定性检查")}</div>
        </div>
      `;
      block3 = `<button id="apReverifyBtn" class="ap-btn primary" ${busy ? "disabled" : ""}>运行确定性检查</button>`;
    }
  } else if (stage === "review_accept") {
    const hint = gate.verifyHint;
    const changedCnt = hint?.changedFiles?.length ?? 0;
    const shortDir = (hint?.repoPath || "").split("/").slice(-2).join("/");
    if (gate.stale) {
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-chip amber">⚠ 交付回执已过期</span>
            <button id="apOpenChecksBtn" class="ap-link">详情 ↗</button>
          </div>
          <div class="ap-muted" style="margin-top:4px;">${esc(gate.staleReason || "上游口径或代码已变更，严禁拿旧证据验收")}</div>
        </div>
      `;
      block3 = `<button id="apReverifyBtn" class="ap-btn primary" ${busy ? "disabled" : ""}>按最新版本重新检查</button>`;
    } else if (gate.status === "awaiting_acceptance" || gate.status === "ready_to_close") {
      block2 = `
        <div class="ap-block">
          <div class="ap-row">
            <span class="ap-chip green">✓ 确定性检查已通过</span>
            <button id="apOpenChecksBtn" class="ap-link">报告 / Diff ↗</button>
          </div>
          <div class="ap-muted" style="margin-top:5px;">体验目录：<span class="ap-mono">${esc(shortDir)}</span></div>
          <div class="ap-muted">变更文件：${changedCnt} 个${hint?.testCommand ? ` · 单测已绿` : ""}</div>
        </div>
      `;
      block3 = `
        <div>
          <button id="apAcceptCloseBtn" class="ap-btn green" ${busy ? "disabled" : ""}>✓ 验收通过并关单</button>
          <div class="ap-subhint">解锁 done 硬门禁并直接推进至「已完成」</div>
          ${showRejectBox ? `
            <div style="margin-top:7px;display:flex;flex-direction:column;gap:5px;">
              <input id="apRejectReason" class="ap-input" placeholder="可选：输入退回编码返工的理由…" />
              <div class="ap-row">
                <button id="apConfirmRejectBtn" class="ap-btn danger" style="padding:5px 8px;" ${busy ? "disabled" : ""}>确认退回编码</button>
                <button id="apCancelRejectBtn" class="ap-link">取消</button>
              </div>
            </div>
          ` : `
            <div class="ap-row" style="justify-content:center;margin-top:6px;">
              <button id="apToggleRejectBtn" class="ap-link">↩ 退回编码返工</button>
            </div>
          `}
        </div>
      `;
    } else {
      block2 = `
        <div class="ap-block">
          <span class="ap-chip amber">尚未完成确定性检查</span>
          <div class="ap-muted" style="margin-top:4px;">${esc((gate.blockReasons || [])[0] || "请先通过确定性检查")}</div>
        </div>
      `;
      block3 = `<button id="apReverifyBtn" class="ap-btn primary" ${busy ? "disabled" : ""}>运行确定性检查</button>`;
    }
  } else if (stage === "done") {
    block2 = `
      <div class="ap-block">
        <div class="ap-row">
          <span class="ap-chip green">✓ 已验收关单</span>
          <button id="apOpenChecksBtn" class="ap-link">交付回执 ↗</button>
        </div>
        <div class="ap-muted" style="margin-top:4px;">回执 ${esc(gate.latestReceiptId || "-")} · 代码 ${esc(gate.latestReceiptCommit || "-")}</div>
      </div>
    `;
  } else {
    block2 = `
      <div class="ap-block">
        <div class="ap-row">
          <span class="ap-muted">移入「需求澄清」列即可自动启动研发治理流。</span>
          <button id="apOpenSopBtn2" class="ap-link">全部 SOP ↗</button>
        </div>
      </div>
    `;
  }

  root.innerHTML = `
    <div class="ap-wrap">
      ${block1}
      ${toast ? `<div class="ap-toast ${toast.err ? "err" : ""}">${esc(toast.text)}</div>` : ""}
      ${block2}
      ${block3}
    </div>
  `;
  resize();

  document.getElementById("apOpenSopBtn")?.addEventListener("click", () => void openModal("sop"));
  document.getElementById("apOpenSopBtn2")?.addEventListener("click", () => void openModal("sop"));
  document.getElementById("apOpenKnowChip")?.addEventListener("click", () => void openModal("knowledge"));
  document.getElementById("apOpenDraftBtn")?.addEventListener("click", () => void openModal("versions"));
  document.getElementById("apOpenVerBtn")?.addEventListener("click", () => void openModal("versions"));
  document.getElementById("apOpenChecksBtn")?.addEventListener("click", () => void openModal("checks"));
  document.getElementById("apOpenChecksBtn2")?.addEventListener("click", () => void openModal("checks"));
  document.getElementById("apRefreshBtn")?.addEventListener("click", () => void refresh());

  document.getElementById("apFreezePrdBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      const r = await invokeHook("freeze_artifact", {
        issue_id: issueId,
        artifact_type: "prd",
        expected_draft_hash: snapshot.pendingPrdDraft?.contentHash || "",
        advance: true,
      });
      toast = { text: `已冻结 PRD v${r.artifact?.version}${r.transitionedTo ? "，已推进至技术方案" : ""}` };
      await loadStatus();
    });
  });

  document.getElementById("apFreezePlanBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      const r = await invokeHook("freeze_artifact", {
        issue_id: issueId,
        artifact_type: "tech_plan",
        expected_draft_hash: snapshot.pendingTechPlanDraft?.contentHash || "",
        advance: true,
      });
      toast = { text: `已冻结方案 v${r.artifact?.version}${r.transitionedTo ? "，已推进至编码交付" : ""}` };
      await loadStatus();
    });
  });

  document.getElementById("apReturnClarifyBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      await invokeHook("return_to_coding", { issue_id: issueId, target_stage: "clarify", reason: "技术方案阶段发现口径需重新澄清" });
      toast = { text: "已退回需求澄清阶段" };
      await loadStatus();
    });
  });

  document.getElementById("apReturnCodingBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      await invokeHook("return_to_coding", { issue_id: issueId, target_stage: "coding" });
      toast = { text: "已退回编码交付并唤醒编码 Agent 修复" };
      await loadStatus();
    });
  });

  document.getElementById("apReverifyBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      const r = await invokeHook("trigger_verification", { issue_id: issueId });
      toast = { text: r.already_running ? "确定性检查正在执行中" : "已开始运行确定性检查" };
      await loadStatus();
    });
  });

  document.getElementById("apAcceptCloseBtn")?.addEventListener("click", () => {
    void runBusy(async () => {
      const r = await invokeHook("decide_acceptance", { issue_id: issueId, outcome: "accepted", advance: true });
      toast = { text: r.transitioned_to === "done" ? "✓ 已验收通过并自动关单" : "✓ 已通过业务验收，现可关闭工单" };
      await loadStatus();
    });
  });

  document.getElementById("apToggleRejectBtn")?.addEventListener("click", () => {
    showRejectBox = true;
    render();
  });
  document.getElementById("apCancelRejectBtn")?.addEventListener("click", () => {
    showRejectBox = false;
    render();
  });
  document.getElementById("apConfirmRejectBtn")?.addEventListener("click", () => {
    const reason = (document.getElementById("apRejectReason")?.value || "").trim();
    void runBusy(async () => {
      await invokeHook("decide_acceptance", { issue_id: issueId, outcome: "rejected", reason, advance: true });
      showRejectBox = false;
      toast = { text: "已退回编码返工并沉淀知识候选" };
      await loadStatus();
    });
  });
}

async function runBusy(fn) {
  busy = true;
  render();
  try {
    await fn();
  } catch (err) {
    toast = { text: err.message || String(err), err: true };
  } finally {
    busy = false;
    render();
  }
}

async function loadStatus() {
  if (!issueId) {
    const ctx = await call("GET", "/context");
    issueId = ctx?.issue?.id || "";
  }
  snapshot = await invokeHook("get_governance_status", { issue_id: issueId });
  if (pollTimer) {
    clearTimeout(pollTimer);
    pollTimer = null;
  }
  if (snapshot?.gate?.status === "verifying") {
    pollTimer = setTimeout(() => void refresh(true), 2000);
  }
}

async function refresh(silent = false) {
  try {
    if (!silent) toast = null;
    await loadStatus();
    render();
  } catch (err) {
    root.innerHTML = `<div class="ap-wrap"><div class="ap-toast err">AgentPlatform 服务暂不可达：${esc(err.message)}</div></div>`;
    resize();
  }
}

void refresh();
