package outboundcomposeadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundreceipt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type docBriefStubHost struct {
	*stubHost
	docBriefMode outboundcompose.Mode
}

func (h *docBriefStubHost) DocBriefMode(context.Context) outboundcompose.Mode {
	return h.docBriefMode
}

// docBriefHookFixture is a deterministic proposal-brief hook provider: it
// counts Prepare calls, captures the last neutral wire request, and returns a
// fixed valid Core-ready brief candidate.
type docBriefHookFixture struct {
	calls atomic.Int32
	mu    sync.Mutex
	last  outboundhookwire.PrepareRequest
	text  string
}

func (f *docBriefHookFixture) provider() OutboundProvider {
	return &hookFuncProvider{
		id: "proposal-brief",
		fn: func(_ context.Context, req outboundhookwire.PrepareRequest) (outboundhookwire.PrepareResult, error) {
			f.calls.Add(1)
			f.mu.Lock()
			f.last = req
			f.mu.Unlock()
			return hookTextResult(f.text), nil
		},
	}
}

func (f *docBriefHookFixture) lastRequest() outboundhookwire.PrepareRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

const adaptValidBrief = `## 决策摘要

### 问题与背景
当前夜间结算对账任务在高峰时段会出现延迟与部分单据积压，导致次日财务核算无法按时闭环。本次方案将夜间对账链路切换为分片重试架构，避免单个异常批次拖慢整体出账进度，并统一补齐监控告警。

### 现状与已完成
已完成核心分片调度改造并在预发环境连续验证三天，异常批次隔离和幂等重放均已跑通；历史存量数据迁移脚本也已准备就绪，当前待确认上线窗口与回滚策略。

### 待拍板事项
- 问题：是否开启七天双写灰度？选项：开启七天双写对比或直接切换。建议与理由：建议开启七天双写，因为可以逐日比对新旧账务差异并降低切换风险。错选代价：若直接切换，发现口径偏差时人工回补成本高。

### 可跳过章节
如仅做上线拍板，可跳过「分片表结构变更明细」与「历史数据回填脚本参数」两个技术实现章节。`

const adaptProposalBody = "# 结算对账改造方案\r\n\r\n" +
	"## 背景\r\n" +
	"本次改造解决 73829104 在夜间高峰期的对账积压问题，保障次日财务核算按时闭环。\r\n\r\n" +
	"## 现状与已完成\r\n" +
	"已完成核心分片调度改造并在预发环境连续验证三天。\r\n\r\n" +
	"## 待拍板\r\n" +
	"- 是否开启七天双写灰度：建议开启七天双写，因为可对比差异降低风险。\r\n\r\n" +
	"## 分片表结构变更明细\r\n" +
	"索引与表字段定义细节。\r\n"

func TestDocWriteLedgerPersistenceRotationZeroPIIAndSymlinkSafety(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ledger := NewDocWriteLedger(dir, func() time.Time { return base })
	ledger.maxSize = 460 // ~225B/line: 2 lines fit, 3rd line triggers exactly one rotation so url1 stays in .1

	url1 := "https://team.feishu.cn/docx/doxcnSecretToken123?from=copylink#section"
	if !ledger.Record(url1, base, "rev1", visiblewrite.ProvenanceAgent, "lark.docx.write", "acct-alpha", visiblewrite.PrivacyExternalShared) {
		t.Fatal("failed to record url1")
	}
	for i := 0; i < 2; i++ {
		u := fmt.Sprintf("https://docs.example.org/proposals/secret-doc-%d?token=leakme", i)
		ledger.Record(u, base.Add(time.Duration(i+1)*time.Minute), "r", visiblewrite.ProvenanceAgent, "doc_brief", "acct-alpha", visiblewrite.PrivacyExternalShared)
	}

	// Verify 0600 permissions, rotation (.1 created), and ZERO PII on disk.
	activePath := filepath.Join(dir, docLedgerFileName)
	backupPath := activePath + ".1"
	info, err := os.Lstat(activePath)
	if err != nil {
		t.Fatalf("lstat active ledger: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("ledger file perm = %o, want 0600", perm)
	}
	if _, err := os.Lstat(backupPath); err != nil {
		t.Fatalf("expected rotated .1 backup file: %v", err)
	}
	for _, p := range []string{activePath, backupPath} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, forbidden := range []string{"doxcnSecretToken123", "team.feishu.cn", "acct-alpha", "secret-doc-", "leakme"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("ledger file %s leaked raw PII %q:\n%s", p, forbidden, text)
			}
		}
	}

	// Reload from disk in a fresh DocWriteLedger and verify Lookup matches via normalized key.
	reloaded := NewDocWriteLedger(dir, func() time.Time { return base.Add(10 * 24 * time.Hour) })
	rec, ok := reloaded.Lookup("https://other-tenant.larkoffice.com/docx/doxcnSecretToken123", "acct-alpha", visiblewrite.PrivacyExternalShared)
	if !ok || rec.Origin() != visiblewrite.ProvenanceAgent || !rec.LastWrittenAt().Equal(base) {
		t.Fatalf("reloaded Lookup failed: ok=%v rec=%+v", ok, rec)
	}

	// Cross-account and stricter PrivacyScope MUST fail closed (Invariant I6).
	if _, ok := reloaded.Lookup(url1, "acct-beta", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("cross-account lookup leaked record across acct-alpha -> acct-beta")
	}
	if _, ok := reloaded.Lookup(url1, "", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("untagged lookup leaked account-scoped record")
	}
	reloaded.Record("https://team.feishu.cn/docx/doxcnPrivate99", base, "r1", visiblewrite.ProvenanceAgent, "doc_brief", "acct-alpha", visiblewrite.PrivacyOwnerPrivate)
	if _, ok := reloaded.Lookup("https://team.feishu.cn/docx/doxcnPrivate99", "acct-alpha", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("owner_private doc record leaked into external_shared lookup")
	}

	// Symlink safety: refuse both reading AND writing/rotating when active or .1 is a symlink.
	symDir := t.TempDir()
	target := filepath.Join(symDir, "victim.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(symDir, docLedgerFileName)); err != nil {
		t.Fatal(err)
	}
	symLedger := NewDocWriteLedger(symDir, func() time.Time { return base })
	symLedger.Record("https://team.feishu.cn/docx/doxcnSymTest1", base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	gotVictim, _ := os.ReadFile(target)
	if string(gotVictim) != "untouched" {
		t.Fatalf("symlink target was overwritten: %q", string(gotVictim))
	}

	// Symlink .1 backup refuses rotation.
	symBackupDir := t.TempDir()
	victim2 := filepath.Join(symBackupDir, "victim2.txt")
	if err := os.WriteFile(victim2, []byte("untouched2"), 0o600); err != nil {
		t.Fatal(err)
	}
	active2 := filepath.Join(symBackupDir, docLedgerFileName)
	if err := os.WriteFile(active2, []byte(strings.Repeat("x", 400)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim2, active2+".1"); err != nil {
		t.Fatal(err)
	}
	symBackupLedger := NewDocWriteLedger(symBackupDir, func() time.Time { return base })
	symBackupLedger.maxSize = 200
	symBackupLedger.Record("https://team.feishu.cn/docx/doxcnSymTest2", base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	gotVictim2, _ := os.ReadFile(victim2)
	if string(gotVictim2) != "untouched2" {
		t.Fatalf("symlink .1 backup target was overwritten: %q", string(gotVictim2))
	}

	// Bounded in-memory index <= maxCap.
	bounded := NewDocWriteLedger("", func() time.Time { return base })
	bounded.maxCap = 8
	for i := 0; i < 20; i++ {
		bounded.Record(fmt.Sprintf("https://team.feishu.cn/docx/doxcnBound%03d", i), base, "r", visiblewrite.ProvenanceAgent, "t", "", visiblewrite.PrivacyExternalShared)
	}
	if bounded.Len() > 8 {
		t.Fatalf("bounded index grew to %d > 8", bounded.Len())
	}
}

func TestRecordNodeDocWriteAndCheckLocalDocLinksModesAndIsolation(t *testing.T) {
	kbDir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	now := t0
	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	sh.mode = outboundcompose.ModeOff
	host := &docBriefStubHost{
		stubHost:     sh,
		docBriefMode: outboundcompose.ModeEnforce,
	}
	comp := New(host, WithClock(func() time.Time { return now }))

	// Record a node docx write (MethodLarkSent) and a legacy doc write.
	docxParams := json.RawMessage(`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/doxcnStale001/blocks/blk_1/children"}`)
	if !comp.RecordNodeDocWrite(docxParams) {
		t.Fatal("expected /open-apis/docx write to be recorded")
	}
	docParams := json.RawMessage(`{"command":"lark-cli","method":"PATCH","path":"/open-apis/doc/v2/doccnOld002/batch_update","account":"acct-work"}`)
	if !comp.RecordNodeDocWrite(docParams) {
		t.Fatal("expected /open-apis/doc write to be recorded")
	}
	// Non-doc IM sends and GET requests must be ignored.
	if comp.RecordNodeDocWrite(json.RawMessage(`{"method":"POST","path":"/open-apis/im/v1/messages"}`)) {
		t.Fatal("IM message send must not be recorded in DocWriteLedger")
	}
	if comp.RecordNodeDocWrite(json.RawMessage(`{"method":"GET","path":"/open-apis/docx/v1/documents/doxcnStale001"}`)) {
		t.Fatal("GET read must not be recorded in DocWriteLedger")
	}

	msgText := "请评审这个方案文档 https://example.feishu.cn/docx/doxcnStale001?from=copy"

	// At +3 days (fresh): no stale hint even in enforce mode.
	now = t0.Add(3 * 24 * time.Hour)
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 0 || hint != "" {
		t.Fatalf("fresh doc falsely flagged: cnt=%d hint=%q", cnt, hint)
	}

	// Advance clock to +9 days (> 7d stale).
	now = t0.Add(9 * 24 * time.Hour)

	// ModeOff: returns (0, "").
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeOff, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 0 || hint != "" {
		t.Fatalf("ModeOff returned (%d, %q), want (0, \"\")", cnt, hint)
	}

	// ModeShadow: detects staleCount=1 and logs anonymous telemetry, returns empty hint (zero card change!).
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeShadow, msgText, "", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 1 || hint != "" {
		t.Fatalf("ModeShadow returned (%d, %q), want (1, \"\")", cnt, hint)
	}

	// ModeEnforce: returns localized non-blocking hint in en / zh-Hans / ja.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, msgText, "", visiblewrite.PrivacyExternalShared, lang, false)
		want := i18n.T(lang, "assistant-outbound.doc_stale_local_hint")
		if cnt != 1 || hint != want {
			t.Fatalf("ModeEnforce lang=%s got (%d, %q), want (1, %q)", lang, cnt, hint, want)
		}
	}

	// Account-scope isolation (I6): acct-work doc MUST match acct-work, NEVER acct-personal or "".
	workMsg := "Review https://example.feishu.cn/docs/doccnOld002"
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "acct-work", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 1 || hint == "" {
		t.Fatalf("same account lookup failed: (%d, %q)", cnt, hint)
	}
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "acct-personal", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 0 || hint != "" {
		t.Fatalf("cross-account lookup leaked stale hint: (%d, %q)", cnt, hint)
	}
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, workMsg, "", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 0 || hint != "" {
		t.Fatalf("empty account lookup leaked acct-work record: (%d, %q)", cnt, hint)
	}

	// Human-authored doc older than 30 days MUST NEVER trigger stale hint.
	comp.DocWriteLedger().Record("https://example.feishu.cn/docx/doxcnHuman003", t0.Add(-30*24*time.Hour), "r1", visiblewrite.ProvenanceHuman, "human", "", visiblewrite.PrivacyExternalShared)
	if cnt, hint := comp.CheckLocalDocLinks(context.Background(), outboundcompose.ModeEnforce, "See https://example.feishu.cn/docx/doxcnHuman003", "", visiblewrite.PrivacyExternalShared, i18n.En, false); cnt != 0 || hint != "" {
		t.Fatalf("human doc falsely triggered stale hint: (%d, %q)", cnt, hint)
	}
}

func TestRunProposalDecisionBriefModesAndLedgerRecord(t *testing.T) {
	kbDir := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sh := newStubHost(t)
	sh.telemetryDir = kbDir
	sh.mode = outboundcompose.ModeOff
	host := &docBriefStubHost{
		stubHost:     sh,
		docBriefMode: outboundcompose.ModeOff,
	}
	hook := &docBriefHookFixture{text: adaptValidBrief}
	src := &hookShadowSource{}
	src.set(hook.provider())
	comp := New(host, WithClock(func() time.Time { return now }), WithHookProviders(src), WithLegacyHookFallbackForTest())

	docURL := "https://team.feishu.cn/docx/doxcnProposal99"
	req := NewDocBriefRequest(
		"mac", "s1",
		visiblewrite.PurposeProposalReview,
		outboundcompose.DocOpNew,
		adaptProposalBody,
		WithDocBriefActionID("act_doc_99"),
		WithDocBriefDocKey(docURL),
		WithDocBriefAccountScope("acct-a"),
		WithDocBriefAsk("请确认七天双写灰度方案"),
	)

	// 1. ModeOff: zero provider calls, untouched rawBody.
	resOff := comp.RunProposalDecisionBrief(context.Background(), req)
	if resOff.Inserted() || resOff.FinalDoc() != adaptProposalBody || hook.calls.Load() != 0 {
		t.Fatalf("ModeOff failed: inserted=%v calls=%d", resOff.Inserted(), hook.calls.Load())
	}

	// 2. ModeShadow: provider runs, returns untouched rawBody with brief text, does NOT record enforce write.
	host.docBriefMode = outboundcompose.ModeShadow
	resShadow := comp.RunProposalDecisionBrief(context.Background(), req)
	if resShadow.Inserted() || resShadow.FinalDoc() != adaptProposalBody || resShadow.BriefText() == "" {
		t.Fatalf("ModeShadow failed: inserted=%v briefLen=%d", resShadow.Inserted(), len(resShadow.BriefText()))
	}
	if hook.calls.Load() != 1 {
		t.Fatalf("ModeShadow provider calls = %d, want 1", hook.calls.Load())
	}
	if _, ok := comp.DocWriteLedger().Lookup(docURL, "acct-a", visiblewrite.PrivacyExternalShared); ok {
		t.Fatal("ModeShadow should not record an enforce write into DocWriteLedger")
	}

	// 3. ModeEnforce: inserts brief above byte-for-byte untouched rawBody and records agent write in DocWriteLedger.
	host.docBriefMode = outboundcompose.ModeEnforce
	resEnf := comp.RunProposalDecisionBrief(context.Background(), req)
	if !resEnf.Inserted() || !strings.HasPrefix(resEnf.FinalDoc(), outboundcompose.DocBriefMarker+"\n") ||
		!strings.HasSuffix(resEnf.FinalDoc(), "\n\n---\n\n"+adaptProposalBody) {
		t.Fatalf("ModeEnforce failed to insert brief cleanly: inserted=%v kind=%s codes=%v",
			resEnf.Inserted(), resEnf.Outcome().Kind(), resEnf.Outcome().GuardCodes())
	}
	rec, ok := comp.DocWriteLedger().Lookup(docURL, "acct-a", visiblewrite.PrivacyExternalShared)
	if !ok || rec.Origin() != visiblewrite.ProvenanceAgent || rec.Tool() != "doc_brief" {
		t.Fatalf("expected agent write recorded in DocWriteLedger, got ok=%v rec=%+v", ok, rec)
	}

	// 4. Partial edit is 100% bypassed even in enforce mode (zero extra provider calls).
	callsBefore := hook.calls.Load()
	partialReq := NewDocBriefRequest(
		"mac", "s1",
		visiblewrite.PurposeProposalReview,
		outboundcompose.DocOpPartialEdit,
		adaptProposalBody,
		WithDocBriefActionID("act_doc_partial"),
	)
	resPartial := comp.RunProposalDecisionBrief(context.Background(), partialReq)
	if resPartial.Inserted() || resPartial.FinalDoc() != adaptProposalBody || hook.calls.Load() != callsBefore {
		t.Fatalf("partial edit must be 100%% bypassed: inserted=%v calls=%d->%d", resPartial.Inserted(), callsBefore, hook.calls.Load())
	}
}

func TestPass1HardeningDocLedgerPollutionPrivacyAndConcurrency(t *testing.T) {
	t.Run("reject_polluting_paths_and_spoofed_hosts", func(t *testing.T) {
		kbDir := t.TempDir()
		sh := newStubHost(t)
		sh.telemetryDir = kbDir
		host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}
		comp := New(host)

		pollutingPayloads := []string{
			`{"command":"lark-cli","method":"POST","path":"/open-apis/docx/v1/documents/blocks/convert"}`,
			`{"command":"lark-cli","method":"POST","path":"/open-apis/doc/v1/documents/blocks/convert"}`,
			`{"command":"lark-cli","method":"POST","path":"/open-apis/wiki/v2/spaces/7001/nodes"}`,
			`{"command":"gh","method":"POST","path":"/repos/acme/docs/issues"}`,
			`{"command":"gh","method":"POST","path":"/repos/acme/wiki/pulls"}`,
			`{"command":"gh","method":"POST","path":"/docs/someToken123"}`,
			`{"command":"lark-cli","method":"POST","path":"/docx/settings"}`,
			`{"command":"lark-cli","method":"POST","path":"/docs/new"}`,
		}
		for _, raw := range pollutingPayloads {
			if comp.RecordNodeDocWrite(json.RawMessage(raw)) {
				t.Fatalf("polluting payload must NOT be recorded in DocWriteLedger: %s", raw)
			}
		}
		if comp.DocWriteLedger().Len() != 0 {
			t.Fatalf("expected empty ledger after rejected payloads, got %d", comp.DocWriteLedger().Len())
		}

		// Reserved web paths and spoofed Notion/Google hosts must NOT extract as doc URLs.
		nonDocMsg := "Links: https://team.feishu.cn/wiki/settings https://team.feishu.cn/wiki/spaces " +
			"https://team.feishu.cn/docs/new https://team.feishu.cn/drive/folder/docs/abc123 " +
			"https://open.feishu.cn/open-apis/docx/v1/documents/blocks/convert " +
			"https://fake-notion.so.evil.com/page/abc https://evil-docs.google.com.attacker.test/edit"
		if keys := ExtractDocRefKeys(nonDocMsg); len(keys) != 0 {
			t.Fatalf("non-doc/spoofed URLs extracted keys %v, want empty", keys)
		}

		// Valid anchored Feishu web URL + valid Notion subdomain still extract cleanly.
		validMsg := "See https://team.feishu.cn/docx/doxcnValid888 and https://team.notion.so/Proposal-abc"
		keys := ExtractDocRefKeys(validMsg)
		if len(keys) != 2 || keys[0] != "feishu:docx/doxcnValid888" || keys[1] != "url:team.notion.so/Proposal-abc" {
			t.Fatalf("valid doc URL extraction = %v", keys)
		}
	})

	t.Run("privacy_scope_drops_internal_and_fail_closes_owner_private", func(t *testing.T) {
		kbDir := t.TempDir()
		sh := newStubHost(t)
		sh.telemetryDir = kbDir
		sh.hasTodo = true
		sh.todoCtx = NewTodoContext("todo1", "Internal Secret Todo", "INTERNAL_WORKSPACE_SECRET_991 and PRIVATE_NOTE_772", "", false)
		host := &docBriefStubHost{stubHost: sh, docBriefMode: outboundcompose.ModeEnforce}

		// The neutral wire request is the only data boundary to the provider:
		// the assembled internal ContextPack (including todo notes) stays in
		// Core and never reaches PrepareRequest.
		hook := &docBriefHookFixture{text: adaptValidBrief}
		src := &hookShadowSource{}
		src.set(hook.provider())
		comp := New(host, WithHookProviders(src), WithLegacyHookFallbackForTest())

		// (a) Default PrivacyExternalShared MUST drop PrivacyInternalWorkspace Todo snippets before the provider.
		reqExt := NewDocBriefRequest(
			"mac", "s1",
			visiblewrite.PurposeProposalReview,
			outboundcompose.DocOpNew,
			adaptProposalBody,
			WithDocBriefActionID("act_priv_ext"),
			WithDocBriefTodoID("todo1"),
			WithDocBriefAccountScope("acct-a"),
		)
		resExt := comp.RunProposalDecisionBrief(context.Background(), reqExt)
		if !resExt.Inserted() || hook.calls.Load() != 1 {
			t.Fatalf("expected external proposal brief to succeed: inserted=%v calls=%d", resExt.Inserted(), hook.calls.Load())
		}
		wire := hook.lastRequest()
		wireBlob := wire.Text + "\n" + wire.Ask
		for _, slot := range wire.Slots {
			wireBlob += "\n" + string(slot.ID) + "=" + slot.Label
		}
		if strings.Contains(wireBlob, "INTERNAL_WORKSPACE_SECRET_991") || strings.Contains(wireBlob, "PRIVATE_NOTE_772") {
			t.Fatalf("internal/private todo notes leaked into the provider wire request:\n%s", wireBlob)
		}

		// (b) Explicit PrivacyOwnerPrivate MUST fail closed with 0 provider calls and untouched rawBody.
		sh.todoCtx = NewTodoContext("todo2", "Restricted Private Todo", "OWNER_PRIVATE_SECRET_883", "", true)
		reqPriv := NewDocBriefRequest(
			"mac", "s1",
			visiblewrite.PurposeProposalReview,
			outboundcompose.DocOpNew,
			adaptProposalBody,
			WithDocBriefActionID("act_priv_owner"),
			WithDocBriefTodoID("todo2"),
			WithDocBriefPrivacyScope(visiblewrite.PrivacyOwnerPrivate),
		)
		resPriv := comp.RunProposalDecisionBrief(context.Background(), reqPriv)
		if resPriv.Inserted() || resPriv.FinalDoc() != adaptProposalBody || hook.calls.Load() != 1 {
			t.Fatalf("PrivacyOwnerPrivate must fail closed with 0 extra provider calls: inserted=%v calls=%d", resPriv.Inserted(), hook.calls.Load())
		}
		if resPriv.Outcome().Kind() != outboundcompose.OutcomeSkippedIneligible {
			t.Fatalf("PrivacyOwnerPrivate outcome = %s, want skipped_ineligible", resPriv.Outcome().Kind())
		}
	})

	t.Run("account_scope_normalization_and_nanosecond_concurrent_order", func(t *testing.T) {
		dir := t.TempDir()
		base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		ledger := NewDocWriteLedger(dir, func() time.Time { return base })

		docURL := "https://team.feishu.cn/docx/doxcnOrderRace1"
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				ts := base.Add(time.Duration(idx+1) * 100 * time.Nanosecond)
				rev := fmt.Sprintf("rev-%d", idx)
				ledger.Record(docURL, ts, rev, visiblewrite.ProvenanceAgent, "lark-cli", "  Acct-Work  ", visiblewrite.PrivacyExternalShared)
			}(i)
		}
		wg.Wait()

		// Case-insensitive + whitespace-trimmed accountScope lookup must match.
		recMem, ok := ledger.Lookup(docURL, "acct-work", visiblewrite.PrivacyExternalShared)
		if !ok || recMem.Revision() != "rev-7" {
			t.Fatalf("in-memory latest write = (%v, %q), want (true, rev-7)", ok, recMem.Revision())
		}

		// Reload from disk and confirm RFC3339Nano preserved the exact same latest revision.
		reloaded := NewDocWriteLedger(dir, func() time.Time { return base })
		recDisk, ok := reloaded.Lookup(docURL, "ACCT-WORK", visiblewrite.PrivacyExternalShared)
		if !ok || recDisk.Revision() != "rev-7" || !recDisk.LastWrittenAt().Equal(base.Add(800*time.Nanosecond)) {
			t.Fatalf("reloaded latest write = (%v, rev=%q, ts=%v), want rev-7 at +800ns", ok, recDisk.Revision(), recDisk.LastWrittenAt())
		}
	})
}

func TestAudienceRegisterPropagationCoreAdaptAndPrepareControlledDoc(t *testing.T) {
	// 1. core_adapt.buildEffectiveCoreIntent: non-engineer registers on env or intent are never
	//    swallowed by default pack=RegisterEngineer, while RegisterExecutive always wins.
	packEng := outboundcompose.BuildContextPack(
		"draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil,
		outboundcompose.WithContextAudienceRegister(visiblewrite.RegisterEngineer),
	)
	packExec := outboundcompose.BuildContextPack(
		"draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil,
		outboundcompose.WithContextAudienceRegister(visiblewrite.RegisterExecutive),
	)
	pol, _ := visiblewrite.LookupBuiltin("message_send")
	for _, reg := range []visiblewrite.AudienceRegister{
		visiblewrite.RegisterCrossTeam,
		visiblewrite.RegisterGeneral,
		visiblewrite.RegisterExternal,
	} {
		envReg := visiblewrite.NewEnvelope(pol, "Latency fell to 42ms under EXP_9.", visiblewrite.WithAudienceRegister(reg))
		// Synthesized-draft path (no explicit req.intent).
		builtNoIntent := buildEffectiveCoreIntent(AsyncPublishRequest{}, envReg, packEng)
		if builtNoIntent.Recipient().Register() != reg {
			t.Fatalf("buildEffectiveCoreIntent(no intent, env=%s, pack=engineer) = %s, want %s", reg, builtNoIntent.Recipient().Register(), reg)
		}
		// Explicit intent with unset register inherits env's non-engineer register over pack=engineer.
		unsetIntent := outboundcompose.NewOutboundIntent(
			outboundcompose.NewRecipientProfile(outboundcompose.AudienceIMDM, true, 1, visiblewrite.AudienceRegister{}, visiblewrite.PrivacyExternalShared, ""),
			visiblewrite.PurposeInform,
			outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
				outboundcompose.NewDisclosableFact("Latency fell to 42ms.", visiblewrite.EpistemicObserved, "m"),
			}),
		)
		builtUnset := buildEffectiveCoreIntent(AsyncPublishRequest{intent: &unsetIntent}, envReg, packEng)
		if builtUnset.Recipient().Register() != reg {
			t.Fatalf("buildEffectiveCoreIntent(unset intent, env=%s, pack=engineer) = %s, want %s", reg, builtUnset.Recipient().Register(), reg)
		}
		// Explicit intent with explicit non-engineer register propagates over pack=engineer,
		// and preserves rec > env > pack tie-breaking.
		explicitIntent := outboundcompose.NewOutboundIntent(
			outboundcompose.NewRecipientProfile(outboundcompose.AudienceIMDM, true, 1, reg, visiblewrite.PrivacyExternalShared, ""),
			visiblewrite.PurposeInform,
			outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
				outboundcompose.NewDisclosableFact("Latency fell to 42ms.", visiblewrite.EpistemicObserved, "m"),
			}),
		)
		envEng := visiblewrite.NewEnvelope(pol, "Latency fell to 42ms under EXP_9.", visiblewrite.WithAudienceRegister(visiblewrite.RegisterEngineer))
		builtExplicit := buildEffectiveCoreIntent(AsyncPublishRequest{intent: &explicitIntent}, envEng, packEng)
		if builtExplicit.Recipient().Register() != reg {
			t.Fatalf("buildEffectiveCoreIntent(explicit intent=%s, env=engineer, pack=engineer) = %s, want %s", reg, builtExplicit.Recipient().Register(), reg)
		}
		// Pack RegisterExecutive still takes highest priority.
		builtExec := buildEffectiveCoreIntent(AsyncPublishRequest{intent: &unsetIntent}, envReg, packExec)
		if builtExec.Recipient().Register() != visiblewrite.RegisterExecutive {
			t.Fatalf("buildEffectiveCoreIntent(env=%s, pack=executive) = %s, want executive", reg, builtExec.Recipient().Register())
		}
	}
	// Tie-break (rec > env > pack) within rank-2 registers.
	envTieCT := visiblewrite.NewEnvelope(pol, "Latency fell to 42ms.", visiblewrite.WithAudienceRegister(visiblewrite.RegisterCrossTeam))
	packTieGen := outboundcompose.BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil,
		outboundcompose.WithContextAudienceRegister(visiblewrite.RegisterGeneral))
	intentTieExt := outboundcompose.NewOutboundIntent(
		outboundcompose.NewRecipientProfile(outboundcompose.AudienceIMDM, true, 1, visiblewrite.RegisterExternal, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeInform,
		outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
			outboundcompose.NewDisclosableFact("Latency fell to 42ms.", visiblewrite.EpistemicObserved, "m"),
		}),
	)
	if got := buildEffectiveCoreIntent(AsyncPublishRequest{intent: &intentTieExt}, envTieCT, packTieGen).Recipient().Register(); got != visiblewrite.RegisterExternal {
		t.Fatalf("buildEffectiveCoreIntent tie-break(rec=external, env=cross_team, pack=general) = %s, want external", got)
	}

	// Monotonic DocBriefRequest.AudienceRegister(): combining req + intent merges monotonically.
	intentExec := outboundcompose.NewOutboundIntent(
		outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, visiblewrite.RegisterExecutive, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeReview,
		outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
			outboundcompose.NewDisclosableFact("Latency fell to 42ms.", visiblewrite.EpistemicObserved, "m"),
		}),
	)
	if got := NewDocBriefRequest("m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefAudienceRegister(visiblewrite.RegisterEngineer), WithDocBriefIntent(intentExec)).AudienceRegister(); got != visiblewrite.RegisterExecutive {
		t.Fatalf("DocBriefRequest.AudienceRegister(req=engineer, intent=executive) = %s, want executive", got)
	}
	intentCT := outboundcompose.NewOutboundIntent(
		outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, visiblewrite.RegisterCrossTeam, visiblewrite.PrivacyExternalShared, ""),
		visiblewrite.PurposeReview,
		outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
			outboundcompose.NewDisclosableFact("Latency fell to 42ms.", visiblewrite.EpistemicObserved, "m"),
		}),
	)
	if got := NewDocBriefRequest("m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefAudienceRegister(visiblewrite.RegisterEngineer), WithDocBriefIntent(intentCT)).AudienceRegister(); got != visiblewrite.RegisterCrossTeam {
		t.Fatalf("DocBriefRequest.AudienceRegister(req=engineer, intent=cross_team) = %s, want cross_team", got)
	}
	if got := NewDocBriefRequest("m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "",
		WithDocBriefAudienceRegister(visiblewrite.RegisterCrossTeam), WithDocBriefIntent(intentTieExt)).AudienceRegister(); got != visiblewrite.RegisterExternal {
		t.Fatalf("DocBriefRequest.AudienceRegister(req=cross_team, intent=external) = %s, want external", got)
	}

	// 2. PrepareControlledDoc + HTTP HandleDocBriefPrepare + MCP CallDocPrepareTool propagate
	//    cross_team / general / external into CoreCompose prompt JSON and Airlock.
	for _, reg := range []visiblewrite.AudienceRegister{
		visiblewrite.RegisterCrossTeam,
		visiblewrite.RegisterGeneral,
		visiblewrite.RegisterExternal,
	} {
		t.Run("doc_tier_"+reg.String(), func(t *testing.T) {
			var capturedRegister string
			comp := New(
				&docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce},
				WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
					var p struct {
						Recipient struct {
							Register string `json:"register"`
						} `json:"recipient"`
					}
					if err := json.Unmarshal([]byte(req.UserPrompt()), &p); err != nil {
						t.Errorf("unmarshal prompt: %v", err)
					}
					capturedRegister = p.Recipient.Register
					return outboundcompose.NewCompletionResponse(
						`{"text":"## Outcome\n\nLatency dropped to 42ms and reliability reached 99.2%.","pre_send_warnings":["Confirm denominator before launch"]}`,
						false, "tier-m", 60, 25,
					), nil
				}}),
			)

			// (a) Direct Go caller via WithDocBriefIntent (without redundant WithDocBriefAudienceRegister).
			intent := outboundcompose.NewOutboundIntent(
				outboundcompose.NewRecipientProfile(outboundcompose.AudienceDoc, true, 0, reg, visiblewrite.PrivacyExternalShared, ""),
				visiblewrite.PurposeReview,
				outboundcompose.WithDisclosableFacts([]outboundcompose.DisclosableFact{
					outboundcompose.NewDisclosableFact("Latency dropped to 42ms and reliability reached 99.2% under EXP_42_STEP_A.", visiblewrite.EpistemicObserved, "metrics"),
				}),
			)
			goReq := NewDocBriefRequest("m1", "s1", visiblewrite.PurposeReview, outboundcompose.DocOpNew, "", WithDocBriefIntent(intent))
			if goReq.AudienceRegister() != reg {
				t.Fatalf("DocBriefRequest.AudienceRegister() = %s, want %s", goReq.AudienceRegister(), reg)
			}
			goRes := comp.PrepareControlledDoc(context.Background(), goReq)
			if !goRes.Applied() || capturedRegister != reg.String() {
				t.Fatalf("PrepareControlledDoc(%s): applied=%v capturedRegister=%q", reg, goRes.Applied(), capturedRegister)
			}

			// (b) HTTP POST /api/v1/assistant/outbound/doc-brief (explicit structured intent).
			capturedRegister = ""
			httpBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
				Title:            "Q4 Plan",
				Purpose:          "review",
				Operation:        "new",
				AudienceRegister: reg.String(),
				Intent: &assistantwire.OutboundDocIntent{
					Purpose:          assistantwire.OutboundDocIntentPurposeReview,
					RequestedAction:  "Please review the rollout schedule.",
					DisclosableFacts: []string{"Latency dropped to 42ms and reliability reached 99.2% under EXP_42_STEP_A."},
				},
			})
			httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(httpBody))
			rec := httptest.NewRecorder()
			comp.HandleDocBriefPrepare(rec, httpReq)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP %s status=%d body=%s", reg, rec.Code, rec.Body.String())
			}
			var httpResp assistantwire.OutboundDocBriefResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &httpResp); err != nil {
				t.Fatalf("decode HTTP response: %v", err)
			}
			if !httpResp.Applied || httpResp.AudienceRegister != reg.String() || capturedRegister != reg.String() {
				t.Fatalf("HTTP %s: applied=%v respReg=%q captured=%q", reg, httpResp.Applied, httpResp.AudienceRegister, capturedRegister)
			}

			// (c) HTTP raw-body proposal_review path without explicit Intent also propagates reg.
			capturedRegister = ""
			rawPropBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
				Title:            "Q4 Proposal",
				RawBody:          adaptProposalBody + "\r\n## Metrics\r\nLatency dropped to 42ms and reliability reached 99.2% under EXP_42_STEP_A.\r\n",
				Purpose:          "proposal_review",
				Operation:        "new",
				AudienceRegister: reg.String(),
			})
			httpRawReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(rawPropBody))
			recRaw := httptest.NewRecorder()
			comp.HandleDocBriefPrepare(recRaw, httpRawReq)
			if recRaw.Code != http.StatusOK {
				t.Fatalf("HTTP raw %s status=%d body=%s", reg, recRaw.Code, recRaw.Body.String())
			}
			var httpRawResp assistantwire.OutboundDocBriefResponse
			if err := json.Unmarshal(recRaw.Body.Bytes(), &httpRawResp); err != nil {
				t.Fatalf("decode HTTP raw response: %v", err)
			}
			if !httpRawResp.Applied || httpRawResp.AudienceRegister != reg.String() || capturedRegister != reg.String() {
				t.Fatalf("HTTP raw %s: applied=%v respReg=%q captured=%q", reg, httpRawResp.Applied, httpRawResp.AudienceRegister, capturedRegister)
			}

			// (d) MCP outbound_doc_prepare tool.
			capturedRegister = ""
			mcpRes := comp.CallDocPrepareTool(context.Background(), "m1", "s1", httpBody)
			if mcpRes.IsError || len(mcpRes.Content) == 0 {
				t.Fatalf("MCP %s returned error/empty: %+v", reg, mcpRes)
			}
			var mcpResp struct {
				Applied          bool   `json:"applied"`
				AudienceRegister string `json:"audience_register"`
			}
			if err := json.Unmarshal([]byte(mcpRes.Content[0].Text), &mcpResp); err != nil {
				t.Fatalf("decode MCP response: %v", err)
			}
			if !mcpResp.Applied || mcpResp.AudienceRegister != reg.String() || capturedRegister != reg.String() {
				t.Fatalf("MCP %s: applied=%v respReg=%q captured=%q", reg, mcpResp.Applied, mcpResp.AudienceRegister, capturedRegister)
			}
		})
	}

	// 3. Explicit audience_register="engineer" fails closed when candidate omits EXP_42_STEP_A,
	//    pack=executive (Leadership chatTitle) promotes cross_team -> executive, and invalid
	//    audience_register="bogus" is rejected with HTTP 400 / MCP error.
	t.Run("engineer_fail_closed_pack_exec_and_invalid_register", func(t *testing.T) {
		var capturedRegister string
		comp := New(
			&docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce},
			WithCompleter(&funcCompleter{fn: func(_ context.Context, req outboundcompose.CompletionRequest) (outboundcompose.CompletionResponse, error) {
				var p struct {
					Recipient struct {
						Register string `json:"register"`
					} `json:"recipient"`
				}
				_ = json.Unmarshal([]byte(req.UserPrompt()), &p)
				capturedRegister = p.Recipient.Register
				return outboundcompose.NewCompletionResponse(
					`{"text":"## Outcome\n\nLatency dropped to 42ms and reliability reached 99.2%."}`,
					false, "tier-m", 60, 25,
				), nil
			}}),
		)

		// (a) Explicit engineer omits EXP_42_STEP_A -> Airlock rejects (applied=false).
		engBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
			Title:            "Engineering Postmortem",
			Purpose:          "review",
			Operation:        "new",
			AudienceRegister: "engineer",
			Intent: &assistantwire.OutboundDocIntent{
				Purpose:          assistantwire.OutboundDocIntentPurposeReview,
				RequestedAction:  "Verify patch.",
				DisclosableFacts: []string{"Latency dropped to 42ms and reliability reached 99.2% under EXP_42_STEP_A."},
			},
		})
		recEng := httptest.NewRecorder()
		comp.HandleDocBriefPrepare(recEng, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(engBody)))
		if recEng.Code != http.StatusOK {
			t.Fatalf("HTTP engineer status=%d body=%s", recEng.Code, recEng.Body.String())
		}
		var engResp assistantwire.OutboundDocBriefResponse
		_ = json.Unmarshal(recEng.Body.Bytes(), &engResp)
		if engResp.Applied || engResp.AudienceRegister != "engineer" || capturedRegister != "engineer" {
			t.Fatalf("engineer omitting EXP_42_STEP_A must fail closed: applied=%v respReg=%q captured=%q", engResp.Applied, engResp.AudienceRegister, capturedRegister)
		}

		// (b) pack=executive (via Q2 Leadership Sync chatTitle) promotes cross_team -> executive in CoreCompose.
		capturedRegister = ""
		execPromoteBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
			Title:            "Q4 Plan",
			ChatTitle:        "Q2 Leadership Sync",
			Purpose:          "review",
			Operation:        "new",
			AudienceRegister: "cross_team",
			Intent: &assistantwire.OutboundDocIntent{
				Purpose:          assistantwire.OutboundDocIntentPurposeReview,
				RequestedAction:  "Approve schedule.",
				DisclosableFacts: []string{"Latency dropped to 42ms and reliability reached 99.2% under EXP_42_STEP_A."},
			},
		})
		recExec := httptest.NewRecorder()
		comp.HandleDocBriefPrepare(recExec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(execPromoteBody)))
		if recExec.Code != http.StatusOK {
			t.Fatalf("HTTP exec-promote status=%d body=%s", recExec.Code, recExec.Body.String())
		}
		var execResp assistantwire.OutboundDocBriefResponse
		_ = json.Unmarshal(recExec.Body.Bytes(), &execResp)
		if !execResp.Applied || capturedRegister != "executive" {
			t.Fatalf("pack=executive promotion failed: applied=%v captured=%q", execResp.Applied, capturedRegister)
		}

		// (c) Invalid audience_register="bogus" rejected by BOTH HTTP (400) and MCP (IsError).
		bogusBody, _ := json.Marshal(assistantwire.OutboundDocBriefRequest{
			Title:            "Bad Register",
			RawBody:          "Body text.",
			AudienceRegister: "bogus",
		})
		recBogus := httptest.NewRecorder()
		comp.HandleDocBriefPrepare(recBogus, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/outbound/doc-brief", bytes.NewReader(bogusBody)))
		if recBogus.Code != http.StatusBadRequest {
			t.Fatalf("HTTP bogus audience_register status=%d, want 400", recBogus.Code)
		}
		if mcpBogus := comp.CallDocPrepareTool(context.Background(), "m1", "s1", bogusBody); !mcpBogus.IsError {
			t.Fatalf("MCP bogus audience_register must return IsError, got %+v", mcpBogus)
		}
	})
}

func TestHookEnforceAudienceFailClosedAndMergedAlignment(t *testing.T) {
	// Zero/invalid register and RegisterEngineer MUST fail closed to AudienceEngineer.
	if got := hookEnforceAudience(visiblewrite.AudienceRegister{}); got != outboundhookwire.AudienceEngineer {
		t.Fatalf("hookEnforceAudience(zero) = %q, want engineer", got)
	}
	if got := hookEnforceAudience(visiblewrite.RegisterEngineer); got != outboundhookwire.AudienceEngineer {
		t.Fatalf("hookEnforceAudience(engineer) = %q, want engineer", got)
	}
	for _, reg := range []visiblewrite.AudienceRegister{
		visiblewrite.RegisterExecutive,
		visiblewrite.RegisterCrossTeam,
		visiblewrite.RegisterGeneral,
		visiblewrite.RegisterExternal,
	} {
		if got := hookEnforceAudience(reg); got != outboundhookwire.AudienceExecutive {
			t.Fatalf("hookEnforceAudience(%s) = %q, want executive", reg, got)
		}
	}

	// buildMessageEnforceRequest aligns Audience with MergeAudienceRegister(env, pack).
	pol, _ := visiblewrite.LookupBuiltin("message_send")
	envCT := visiblewrite.NewEnvelope(pol, "Latency fell to 42ms.", visiblewrite.WithAudienceRegister(visiblewrite.RegisterCrossTeam))
	envEng := visiblewrite.NewEnvelope(pol, "Latency fell to 42ms.", visiblewrite.WithAudienceRegister(visiblewrite.RegisterEngineer))
	packEng := outboundcompose.BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil,
		outboundcompose.WithContextAudienceRegister(visiblewrite.RegisterEngineer))
	packCT := outboundcompose.BuildContextPack("draft", visiblewrite.PrivacyExternalShared, "", nil, nil, nil,
		outboundcompose.WithContextAudienceRegister(visiblewrite.RegisterCrossTeam))

	if got := buildMessageEnforceRequest(envCT, visiblewrite.PrepareEnvelope(envCT), packEng).Audience; got != outboundhookwire.AudienceExecutive {
		t.Fatalf("buildMessageEnforceRequest(env=cross_team, pack=engineer) = %q, want executive", got)
	}
	if got := buildMessageEnforceRequest(envEng, visiblewrite.PrepareEnvelope(envEng), packCT).Audience; got != outboundhookwire.AudienceExecutive {
		t.Fatalf("buildMessageEnforceRequest(env=engineer, pack=cross_team) = %q, want executive", got)
	}
	if got := buildMessageEnforceRequest(envEng, visiblewrite.PrepareEnvelope(envEng), packEng).Audience; got != outboundhookwire.AudienceEngineer {
		t.Fatalf("buildMessageEnforceRequest(env=engineer, pack=engineer) = %q, want engineer", got)
	}
	if got := buildMessageEnforceRequest(visiblewrite.Envelope{}, visiblewrite.PreparedWrite{}, outboundcompose.ContextPack{}).Audience; got != outboundhookwire.AudienceEngineer {
		t.Fatalf("buildMessageEnforceRequest(zero, zero) = %q, want engineer", got)
	}

	// composeDocBriefViaHook aligns Audience with MergeAudienceRegister(env, pack):
	// engineer env + executive pack (Leadership chatTitle) sends AudienceExecutive to provider.
	hook := &docBriefHookFixture{text: adaptValidBrief}
	src := &hookShadowSource{}
	src.set(hook.provider())
	comp := New(&docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce},
		WithHookProviders(src), WithLegacyHookFallbackForTest())
	docReq := NewDocBriefRequest("m1", "s1", visiblewrite.PurposeProposalReview, outboundcompose.DocOpNew, adaptProposalBody,
		WithDocBriefAudienceRegister(visiblewrite.RegisterEngineer),
		WithDocBriefChatTarget("", "", "Q2 Leadership Sync"),
		WithDocBriefAsk("Approve schedule"),
	)
	res := comp.RunProposalDecisionBrief(context.Background(), docReq)
	if !res.Inserted() || hook.lastRequest().Audience != outboundhookwire.AudienceExecutive {
		t.Fatalf("composeDocBriefViaHook(env=engineer, pack=executive): inserted=%v audience=%q", res.Inserted(), hook.lastRequest().Audience)
	}
}

func TestAttachReadbackEmptyFinalDocNeverSettlesPlatformSent(t *testing.T) {
	comp := New(&docBriefStubHost{stubHost: newStubHost(t), docBriefMode: outboundcompose.ModeEnforce})
	actionID := comp.BeginMessageSendIngress()
	comp.ActionLedger().UpdateEligibility(actionID, "doc", "main", outboundreceipt.AudienceExternalHuman, true, outboundreceipt.EligibilityEligible)

	// Phase-2 pure readback with empty rawBody (finalDoc == "") and non-empty writtenContent
	// MUST NOT settle PlatformSent onto ActionLedger with an empty approvedHash.
	res := comp.PrepareControlledDoc(context.Background(), NewDocBriefRequest(
		"m1", "s1", visiblewrite.PurposeInform, outboundcompose.DocOpNew, "",
		WithDocBriefActionID(actionID),
		WithDocBriefWrittenContent("## Remote Doc\nBody text.", "markdown"),
	))
	_ = res
	rec, ok := comp.ActionLedger().Get(actionID)
	if !ok {
		t.Fatalf("expected ActionReceipt for %s", actionID)
	}
	if rec.PlatformOutcome() == outboundreceipt.PlatformSent {
		t.Fatalf("empty finalDoc readback must not settle PlatformSent onto ActionLedger: rec=%+v", rec)
	}
}
