package network

import (
	"strings"
	"testing"

	"github.com/yourname/freev6/internal/mihomo"
	"github.com/yourname/freev6/internal/warp"
)

// TunDeviceName 必须与 mihomo 渲染出的 tun.device 一致，否则 ICS 切换
// 脚本按名找不到 TUN 连接。
func TestTunDeviceNameMatchesMihomoConfig(t *testing.T) {
	device := mihomoTunDevice(t)
	if device != TunDeviceName {
		t.Fatalf("tun device mismatch: config renders %q, ics expects %q", device, TunDeviceName)
	}
}

// mihomoTunDevice 渲染真实配置并抽取 tun.device 的值。
func mihomoTunDevice(t *testing.T) string {
	t.Helper()
	config, err := mihomo.Render(warp.Device{
		PrivateKey: "private", PeerPublicKey: "peer",
		IPv4: "172.16.0.2", IPv6: "2606:4700::2",
	})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "device: "
	idx := strings.Index(config, marker)
	if idx < 0 {
		t.Fatalf("rendered config has no tun device:\n%.400s", config)
	}
	rest := config[idx+len(marker):]
	if end := strings.IndexAny(rest, "\r\n"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// 解析共享状态数组（正常形态）。
func TestParsePowerShellSharingArray(t *testing.T) {
	data := `[
	  {"name":"WLAN","guid":"{AAA}","device":"Intel Wi-Fi","enabled":true,"kind":"public"},
	  {"name":"Local Area Connection* 3","guid":"{BBB}","device":"Microsoft Wi-Fi Direct Virtual Adapter","enabled":true,"kind":"private"},
	  {"name":"Ethernet","guid":"{CCC}","device":"Realtek","enabled":false,"kind":"public"}
	]`
	sharing, err := ParsePowerShellSharing([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(sharing) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(sharing))
	}
	if sharing[0].Name != "WLAN" || !sharing[0].Enabled || sharing[0].Kind != "public" {
		t.Fatalf("unexpected first entry: %+v", sharing[0])
	}
	if sharing[1].Kind != "private" || sharing[1].Guid != "{BBB}" {
		t.Fatalf("unexpected second entry: %+v", sharing[1])
	}
}

// PowerShell 对单元素数组输出对象 —— 单对象形态也要能解析。
func TestParsePowerShellSharingSingleObject(t *testing.T) {
	sharing, err := ParsePowerShellSharing([]byte(`{"name":"WLAN","guid":"{AAA}","enabled":true,"kind":"public"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(sharing) != 1 || sharing[0].Name != "WLAN" {
		t.Fatalf("unexpected result: %+v", sharing)
	}
}

// 空输出（无共享连接）→ 空列表而不是错误。
func TestParsePowerShellSharingEmpty(t *testing.T) {
	sharing, err := ParsePowerShellSharing([]byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sharing) != 0 {
		t.Fatalf("expected empty, got %+v", sharing)
	}
	// kind 非法的条目被丢弃，不让坏数据进入还原脚本
	sharing, err = ParsePowerShellSharing([]byte(`{"name":"X","guid":"{X}","enabled":true,"kind":"weird"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(sharing) != 0 {
		t.Fatalf("entry with invalid kind must be dropped, got %+v", sharing)
	}
}

// 探测脚本要带上网关地址参数，输出解析要覆盖两种形态。
func TestBuildHotspotDetectCommandAndParse(t *testing.T) {
	cmd := BuildHotspotDetectCommand()
	if !strings.Contains(cmd, "'"+DefaultHotspotGateway+"'") {
		t.Fatalf("detect command must embed gateway literal:\n%s", cmd)
	}
	if !strings.Contains(cmd, "$mgr.TetheringOperationalState") || strings.Contains(cmd, ".TetheringState") {
		t.Fatalf("detect command must read the real WinRT TetheringOperationalState member:\n%s", cmd)
	}
	status, err := ParseHotspotStatus([]byte(`{"active":true,"privateAlias":"Local Area Connection* 3","privateIP":"192.168.137.1","tethering":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if !status.Active || status.PrivateAlias == "" || status.PrivateIP != DefaultHotspotGateway {
		t.Fatalf("unexpected status: %+v", status)
	}
	if _, err := ParseHotspotStatus([]byte("")); err == nil {
		t.Fatal("empty detect output must be an error")
	}
	if _, err := ParseHotspotStatus([]byte("not json")); err == nil {
		t.Fatal("garbage detect output must be an error")
	}
}

// 经典切换脚本：TUN 设 PUBLIC、热点私有侧设 PRIVATE，参数正确引用。
func TestBuildICSSwitchScript(t *testing.T) {
	script := BuildICSSwitchScript("Local Area Connection* 3")
	for _, expected := range []string{
		"New-Object -ComObject HNetCfg.HNetShare",
		"$tc.EnableSharing(0)",
		"$pc.EnableSharing(1)",
		"'Local Area Connection* 3'",
		"'" + TunDeviceName + "'",
		"$ErrorActionPreference='Stop'",
	} {
		if !strings.Contains(script, expected) {
			t.Errorf("switch script missing %q:\n%s", expected, script)
		}
	}
	// 单引号注入防护：别名里的单引号被翻倍
	script = BuildICSSwitchScript("it's-a-conn")
	if !strings.Contains(script, "'it''s-a-conn'") {
		t.Fatalf("single quote must be escaped:\n%s", script)
	}
}

// 还原脚本：每个基线条目按 guid 恢复角色；FreeV6TUN 不在基线里 → 禁用共享。
func TestBuildICSRestoreScript(t *testing.T) {
	sharing := []SharingSnapshot{
		{Name: "WLAN", Guid: "{AAA}", Enabled: true, Kind: "public"},
		{Name: "Ethernet", Guid: "{CCC}", Enabled: false, Kind: "public"},
	}
	script := BuildICSRestoreScript(sharing, TunDeviceName)
	for _, expected := range []string{
		"'{AAA}'", // guid 条目
		"e=$true", // 原 PUBLIC
		"t=0",
		"'{CCC}'",
		"e=$false", // 原未共享
		"'" + TunDeviceName + "'",
		"$s.DisableSharing()",
		"$errors +=", // 单连接失败要汇总
	} {
		if !strings.Contains(script, expected) {
			t.Errorf("restore script missing %q:\n%s", expected, script)
		}
	}
}

// WinRT 切换脚本：改绑目标必须是 TunDeviceName 字面量（回归：字符串拼接
// 曾把 Go 表达式原样写进 PowerShell）；成败以 TetheringOperationalState 轮询为准，
// 绝不读异步 op 的 .Status/GetResults（部分机器上该属性为空，曾把进行中
// 的启动误判为“启动热点未完成”的假失败）；定位失败必须发生在停止之前。
func TestBuildWinRTSwitchScript(t *testing.T) {
	script := BuildWinRTSwitchScript("USTB-Student 2")
	if !strings.Contains(script, "'"+TunDeviceName+"'") {
		t.Fatalf("winrt switch must reference tun device literal:\n%s", script)
	}
	if strings.Contains(script, "+ TunDeviceName +") || strings.Contains(script, "psQuote") {
		t.Fatalf("Go expression leaked into PowerShell script:\n%s", script)
	}
	// 原上游由调用方给定，脚本不再自己按网卡名猜：那个猜测在「网卡显示名
	// != 连接配置名」的机器上恒为空，等于让失败回滚永远空转。
	if !strings.Contains(script, "'USTB-Student 2'") {
		t.Fatal("switch script must embed the upstream given by the caller")
	}
	if strings.Contains(script, "$p.ProfileName -eq $wlan.Name") {
		t.Fatal("switch script must not re-derive the upstream from the adapter name")
	}
	// 参数为空、上游已消失都必须先于任何停止动作失败：热点一旦停了，这两
	// 种情况都没有东西可以拉回来。它们也必须落在 preflight 阶段里 —— 调用方
	// 靠 stage 判断「热点分毫未动」，才不会去重启一个好好的热点。
	stoppedStage := strings.Index(script, "$stage = 'stopping'")
	if stoppedStage < 0 {
		t.Fatal("switch script must mark the stop phase")
	}
	for _, expected := range []string{"未提供热点原上游", "原上游连接配置", "'preflight'"} {
		idx := strings.Index(script, expected)
		stop := strings.Index(script, "StopTetheringAsync")
		if idx < 0 || stop < 0 || idx > stop {
			t.Fatalf("upstream preflight %q (idx %d) must precede any stop (idx %d)", expected, idx, stop)
		}
		if expected != "'preflight'" && idx > stoppedStage {
			t.Fatalf("upstream preflight %q must stay inside the preflight stage", expected)
		}
	}
	// 失败也要输出结构化结果：靠退出码无法区分「停在准备阶段」与「已经停过
	// 热点」，而这两种情况需要完全不同的善后。
	if !strings.Contains(script, "stage=$stage") || !strings.Contains(script, "ok=$done") {
		t.Fatal("switch script must always emit {ok, stage, originalProfile, error}")
	}
	// 脚本自己回滚成功时要标出来：否则调用方会再「恢复」一次，把这个已经
	// 回到原上游的热点又停一遍。
	if !strings.Contains(script, "$stage = 'recovered'") {
		t.Fatal("switch script must mark a successful in-script rollback")
	}
	for _, expected := range []string{"StartTetheringAsync", "StopTetheringAsync", "originalProfile", "TetheringOperationalState", "Wait-Heat", DefaultHotspotGateway, "IsNullOrWhiteSpace"} {
		if !strings.Contains(script, expected) {
			t.Errorf("winrt switch missing %q", expected)
		}
	}
	// 双层判定：状态投影读空的机器必须能退回网关 IP 探测（Get-TetherState
	// 时代第一个空读数就返回，三段轮询全部超时仍报假失败）。
	if !strings.Contains(script, "Test-HeatUp") || !strings.Contains(script, "Get-NetIPAddress") {
		t.Fatal("switch script must fall back to gateway IP probing when state reads are empty")
	}
	if strings.Contains(script, "Wait-Op") || strings.Contains(script, "op2.Status") || strings.Contains(script, ".GetResults") {
		t.Fatal("switch script must judge by TetheringOperationalState polling, never by async op .Status/GetResults")
	}
	// 先定位 tunP（含 not-found 抛错），再发生任何停止动作：否则热点
	// 停了之后才发现目标不存在，就没人把它拉起来。
	locate := strings.Index(script, "connection profile not found")
	stop := strings.Index(script, "StopTetheringAsync")
	if locate < 0 || stop < 0 || locate > stop {
		t.Fatalf("tunP lookup (idx %d) must precede any stop (idx %d)", locate, stop)
	}
	// 回滚失败必须把结果写进错误消息，便于区分“已恢复/未恢复”
	if !strings.Contains(script, "已恢复原上游") || !strings.Contains(script, "未能恢复原上游") {
		t.Fatal("switch failure must report rollback outcome in the message")
	}
	// 回滚直接用停止前解析好的 $origP：再查一次就可能查不到，等于把热点
	// 留在关闭状态。
	if !strings.Contains(script, "CreateFromConnectionProfile($origP).StartTetheringAsync()") {
		t.Fatal("switch rollback must reuse the resolved upstream profile object")
	}
	// P1：缓存 manager 可能不承载热点（网关探测判活来自别的配置）。停止后必须
	// 等确认关闭；未确认时逐个配置补停再等，仍确认不了必须在 Start TUN 前
	// 按失败退出，不能带着仍开着的旧热点去启动 TUN（网关会让 Wait-Up 假成功）。
	stopOk := strings.Index(script, "$stopConfirmed = Wait-Heat 'Down' 40")
	retryStop := strings.Index(script, "$stopConfirmed = Wait-Heat 'Down' 25")
	stopFail := strings.Index(script, "热点未确认停止")
	startStage := strings.Index(script, "$stage = 'starting'")
	startTun := strings.Index(script, "CreateFromConnectionProfile($tunP).StartTetheringAsync()")
	if stopOk < 0 || retryStop < 0 || stopFail < 0 || startStage < 0 || startTun < 0 {
		t.Fatalf("switch stop confirmation missing (ok=%d retry=%d fail=%d stage=%d start=%d)", stopOk, retryStop, stopFail, startStage, startTun)
	}
	if !(stopOk < retryStop && retryStop < stopFail && stopFail < startStage && startStage < startTun) {
		t.Fatalf("switch must confirm stop (with per-profile fallback) before starting TUN (ok=%d retry=%d fail=%d stage=%d start=%d)", stopOk, retryStop, stopFail, startStage, startTun)
	}
	if strings.Count(script, "foreach ($p in $profiles)") < 3 {
		t.Error("switch needs both the initial per-profile fallback and the unconfirmed-stop retry over all profiles")
	}
}

// 切换失败后要不要「把热点拉回来」，取决于脚本走到了哪一步：preflight
// 阶段的失败没有动过热点，脚本自己回滚成功的也已经在原上游上跑着 —— 这两种
// 情况再恢复只会白停一次，甚至因为同一个原因再也拉不起来。空 Stage（脚本被
// 杀/输出不可解析）按最坏情况处理。
func TestWinRTSwitchResultNeedsHotspotRecovery(t *testing.T) {
	cases := map[string]struct {
		stage string
		want  bool
	}{
		"preflight": {stage: "preflight", want: false},
		"recovered": {stage: "recovered", want: false},
		"done":      {stage: "done", want: false},
		"stopping":  {stage: "stopping", want: true},
		"starting":  {stage: "starting", want: true},
		"no output": {stage: "", want: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := (WinRTSwitchResult{Stage: c.stage}).NeedsHotspotRecovery(); got != c.want {
				t.Fatalf("NeedsHotspotRecovery(%q) = %v, want %v", c.stage, got, c.want)
			}
		})
	}
}

// WinRT 还原脚本：回绑到记录的原上游；输出 restarted/reason；同样只看
// 真实状态轮询，不读异步 op 属性。
func TestBuildWinRTRestoreScript(t *testing.T) {
	script := BuildWinRTRestoreScript("WLAN")
	if !strings.Contains(script, "'WLAN'") {
		t.Fatalf("restore must embed original profile:\n%s", script)
	}
	for _, expected := range []string{"not-running", "restarted", "StartTetheringAsync", "TetheringOperationalState", "Wait-Heat", DefaultHotspotGateway, "IsNullOrWhiteSpace", "Get-NetIPAddress", "Get-SettledHeatState", "Wait-HeatSettled 75", "indeterminate", "stop-not-confirmed", "$downConfirmed = Wait-Heat 'Down' 40", "$downConfirmed = Wait-Heat 'Down' 25"} {
		if !strings.Contains(script, expected) {
			t.Errorf("winrt restore missing %q", expected)
		}
	}
	// P1：停下绑在 TUN 上的热点后必须确认关闭；未确认时逐个配置补停再等，
	// 仍确认不了就 stop-not-confirmed，不再 Start 目标上游（旧热点若仍在原处，
	// 网关会让 Wait-Up 假成功，留下死热点）。
	stopCheck := strings.Index(script, "$downConfirmed = Wait-Heat 'Down' 40")
	stopNotConfirmed := strings.Index(script, "$reason = 'stop-not-confirmed")
	startTarget := strings.Index(script, "CreateFromConnectionProfile($target).StartTetheringAsync()")
	guardStart := strings.Index(script, "if ($reason -eq '') {\n        try { $null = $tm::CreateFromConnectionProfile($target).StartTetheringAsync() }")
	if stopCheck < 0 || stopNotConfirmed < 0 || startTarget < 0 || guardStart < 0 || !(stopCheck < stopNotConfirmed && stopNotConfirmed < startTarget) {
		t.Fatalf("restore must confirm stop before starting the target profile (check=%d notConfirmed=%d guard=%d start=%d)", stopCheck, stopNotConfirmed, guardStart, startTarget)
	}
	if strings.Contains(script, "Wait-Op") || strings.Contains(script, "op2.Status") || strings.Contains(script, ".GetResults") {
		t.Fatal("restore script must judge by TetheringOperationalState polling, never by async op .Status/GetResults")
	}
	// not-running 只能在状态落定后写入：等待超时的 indeterminate 不能被
	// 随后的 if (-not $up) 覆盖，否则过渡态又会被当成「本就关闭」。
	if !strings.Contains(script, "if ($reason -eq '' -and -not $up) { $reason = 'not-running' }") {
		t.Fatal("restore must only report not-running once the state has settled")
	}
	if strings.Contains(script, "if (-not $up) { $reason = 'not-running' }") {
		t.Fatal("restore must not treat an unsettled/indeterminate state as not-running")
	}
	// 等待落定必须发生在任何停止/启动动作之前；成功分支只分类等待返回的
	// 那次落定观测（$settled），绝不再调 Test-HeatUp / Get-HeatState 重读
	// —— 两次读取之间从 On 滑到 InTransition/Unknown 会被误报 not-running。
	waitCall := strings.Index(script, "$settled = Wait-HeatSettled 75")
	settleNull := strings.Index(script, "if ($null -eq $settled) {")
	settleReason := strings.Index(script, "$reason = 'indeterminate (final: ' + (Get-HeatState) + ')'")
	classifyUp := strings.Index(script, "  $up = ($settled -eq 'On')")
	notRunning := strings.Index(script, "if ($reason -eq '' -and -not $up) { $reason = 'not-running' }")
	firstAction := strings.Index(script, "StopTetheringAsync")
	if waitCall < 0 || settleNull < 0 || settleReason < 0 || classifyUp < 0 || notRunning < 0 || firstAction < 0 {
		t.Fatalf("restore settle decision missing (wait=%d null=%d reason=%d classify=%d notRunning=%d firstAction=%d)", waitCall, settleNull, settleReason, classifyUp, notRunning, firstAction)
	}
	if !(waitCall < settleNull && settleNull < settleReason && settleReason < classifyUp && classifyUp < notRunning && notRunning < firstAction) {
		t.Fatalf("restore must classify the settled observation before touching tethering (wait=%d null=%d reason=%d classify=%d notRunning=%d firstAction=%d)", waitCall, settleNull, settleReason, classifyUp, notRunning, firstAction)
	}
	// 落定等待之后到第一个停止/启动动作之间不得再重读状态做判定。
	// （indeterminate 诊断里的 Get-HeatState 只拼进错误原因，不参与分类。）
	decision := script[classifyUp:firstAction]
	for _, reRead := range []string{"Test-HeatUp", "Get-HeatState", "Get-SettledHeatState", "Wait-HeatSettled", "Test-HeatDown"} {
		if strings.Contains(decision, reRead) {
			t.Errorf("restore decision after the settled wait must not re-read via %s:\n%s", reRead, decision)
		}
	}
	// 等待返回值本身就是分类依据：落定后的非 On（Off 或确认关闭空串）才
	// not-running；$null（超时）只写 indeterminate，绝不能落到 not-running。
	if strings.Contains(script, "$settled -eq $false") || strings.Contains(script, "if ($settled)") {
		t.Error("restore must not coerce the settled observation to bool (an empty string is a confirmed Off, not a timeout)")
	}
	if got := strings.Count(script[waitCall:firstAction], "Wait-HeatSettled"); got != 1 {
		t.Errorf("restore must call Wait-HeatSettled exactly once between the wait and the first action, got %d occurrences", got)
	}
	// 单引号注入防护
	script = BuildWinRTRestoreScript("it's wlan")
	if !strings.Contains(script, "'it''s wlan'") {
		t.Fatalf("single quote must be escaped:\n%s", script)
	}
}

// HotspotActive：切换时记录的私网地址出现在本机网卡上 → 在线；
// 消失 → 断开；未记录地址 → 保守视为在线（避免误报）。
func TestHotspotActive(t *testing.T) {
	orig := listInterfaceIPs
	defer func() { listInterfaceIPs = orig }()

	listInterfaceIPs = func() []string { return []string{"192.168.137.1", "10.0.0.5"} }
	if !HotspotActive(&HotspotMeta{Applied: true, PrivateIP: "192.168.137.1"}) {
		t.Fatal("gateway present must report active")
	}
	listInterfaceIPs = func() []string { return []string{"10.0.0.5"} }
	if HotspotActive(&HotspotMeta{Applied: true, PrivateIP: "192.168.137.1"}) {
		t.Fatal("gateway gone must report disconnected")
	}
	listInterfaceIPs = func() []string { return nil }
	if !HotspotActive(&HotspotMeta{Applied: true}) {
		t.Fatal("no recorded address must stay conservative-active")
	}
	if !HotspotActive(nil) || !HotspotActive(&HotspotMeta{Applied: false}) {
		t.Fatal("nil/not-applied must not report disconnected")
	}
}

// jsonUnmarshalFlexible：正常 JSON 直接解析；混入噪声行时截取最后一段。
func TestJSONUnmarshalFlexible(t *testing.T) {
	var out struct {
		Errors []string `json:"errors"`
	}
	if err := jsonUnmarshalFlexible([]byte(`{"errors":[]}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if err := jsonUnmarshalFlexible([]byte("WARNING: something\n{\"errors\":[\"a\"]}"), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Errors) != 1 || out.Errors[0] != "a" {
		t.Fatalf("unexpected: %+v", out)
	}
	if err := jsonUnmarshalFlexible([]byte("no json at all"), &out); err == nil {
		t.Fatal("non-JSON output must error")
	}
	if err := jsonUnmarshalFlexible([]byte("  "), &out); err == nil {
		t.Fatal("empty output must error")
	}
}

// WinRT 原上游探测脚本必须只读：它跑在「停热点」之前，任何 Stop/Start 调用
// 都会把「抢在停机前留痕」变成一次真实故障。
//
// 名字必须是 WinRT 的 ProfileName：网络配置 API（Get-NetConnectionProfile）
// 与 WinRT 不是同一套命名空间，重名 SSID 重建过配置时前者是 "USTB-Student 2"、
// 后者是 "USTB-Student"（线上实测）。拿错这一边，切换脚本只会报「连接配置
// 不存在」而放弃。
//
// 取哪条链路也要取真正承载流量的那条：默认路由所在的物理网卡。按「第一个 Up
// 的物理网卡」猜在有线+无线同时在线时会指错，而指错的上游在失败回滚里同样
// 拉不起热点。
func TestBuildWinRTProfileProbeScript(t *testing.T) {
	script := BuildWinRTProfileProbeScript()
	for _, forbidden := range []string{"StopTetheringAsync", "StartTetheringAsync", "EnableSharing", "DisableSharing", "Get-NetConnectionProfile"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("probe script must stay read-only and WinRT-native, found %q", forbidden)
		}
	}
	for _, expected := range []string{"originalProfile", "Get-NetAdapter", "Get-NetRoute", "InterfaceGuid", "GetConnectionProfiles", "GetConnectedSsid", "IsWlanConnectionProfile", "$phys.Name -contains $_.InterfaceAlias"} {
		if !strings.Contains(script, expected) {
			t.Errorf("probe script missing %q", expected)
		}
	}
	// 只在物理网卡里选默认路由：TUN 在免流运行时 metric 最低，不限定就会
	// 把 TUN 自己当成热点上游。
	if !strings.Contains(script, "-Physical") {
		t.Fatal("probe must restrict route lookup to physical adapters")
	}
	// 同一块网卡上挂着几十条已保存配置，必须按「正在连接」挑，否则会把热点
	// 绑到隔壁宿舍的 SSID 上。
	if !strings.Contains(script, "GetNetworkConnectivityLevel") {
		t.Fatal("probe must tell the connected profile from saved ones")
	}
}

// 切换失败后的恢复脚本与还原脚本只差一点：热点关着时也要拉起。这是唯一会
// 主动打开热点的路径 —— 它只跑在「刚刚因为切换失败把热点关掉」的现场。
func TestBuildWinRTRecoverScript(t *testing.T) {
	recoverScript := BuildWinRTRecoverScript("USTB-Student 2")
	if !strings.Contains(recoverScript, "'USTB-Student 2'") {
		t.Fatal("recover script must embed the original upstream")
	}
	if !strings.Contains(recoverScript, "StartTetheringAsync") || !strings.Contains(recoverScript, "restarted") {
		t.Fatal("recover script must start tethering and report the outcome")
	}
	if strings.Contains(recoverScript, "'not-running'") {
		t.Fatal("recover script must start the hotspot even when it is currently off")
	}
	// 与还原脚本共用骨架：状态判定必须一致，否则「还原成功」和「恢复成功」
	// 会各说一套。
	restoreScript := BuildWinRTRestoreScript("USTB-Student 2")
	if !strings.Contains(restoreScript, "'not-running'") {
		t.Fatal("restore script must keep skipping a hotspot the user turned off")
	}
	for _, shared := range []string{"Get-HeatState", "Wait-Heat", "original-profile-missing", "start-failed"} {
		if !strings.Contains(recoverScript, shared) || !strings.Contains(restoreScript, shared) {
			t.Fatalf("recover and restore must share %q", shared)
		}
	}
	// 恢复路径同样先等状态落定：过渡态/未知超时后报 indeterminate（而非
	// 当成关闭就直接拉起），RecoverWinRT 据此返回错误、快照保留到下次自愈。
	for _, expected := range []string{"Get-SettledHeatState", "$settled = Wait-HeatSettled 75", "if ($null -eq $settled) {", "$reason = 'indeterminate (final: ' + (Get-HeatState) + ')'", "$up = ($settled -eq 'On')"} {
		if !strings.Contains(recoverScript, expected) {
			t.Errorf("recover script missing settled-state wait %q", expected)
		}
	}
	if strings.Contains(recoverScript, "if ($reason -eq '' -and -not $up)") {
		t.Fatal("recover script must not adopt the restore-only not-running skip")
	}
	settleWait := strings.Index(recoverScript, "$settled = Wait-HeatSettled 75")
	classifyUp := strings.Index(recoverScript, "$up = ($settled -eq 'On')")
	firstAction := strings.Index(recoverScript, "StopTetheringAsync")
	if settleWait < 0 || classifyUp < 0 || firstAction < 0 || !(settleWait < classifyUp && classifyUp < firstAction) {
		t.Fatalf("recover must wait for a settled state and classify it before stopping/starting tethering (settleWait=%d classifyUp=%d firstAction=%d)", settleWait, classifyUp, firstAction)
	}
	decision := recoverScript[classifyUp:firstAction]
	for _, reRead := range []string{"Test-HeatUp", "Get-HeatState", "Get-SettledHeatState", "Wait-HeatSettled", "Test-HeatDown"} {
		if strings.Contains(decision, reRead) {
			t.Errorf("recover decision after the settled wait must not re-read via %s:\n%s", reRead, decision)
		}
	}
	if got := strings.Count(recoverScript[settleWait:firstAction], "Wait-HeatSettled"); got != 1 {
		t.Errorf("recover must call Wait-HeatSettled exactly once between the wait and the first action, got %d occurrences", got)
	}
}

// P0-2：Wait-Heat 的每个 tick 以前都对全部连接配置重新
// CreateFromConnectionProfile 并读 TetheringOperationalState（本机 27 条 ~0.5 s/tick），
// 再加 500 ms sleep，是停止 4–18 s 长尾的主因。现在只轮询脚本已缓存的
// 目标 manager，tick 200 ms；各阶段 ticks 等比放大，总预算不变。
func TestWinRTHeatPollingUsesCachedTargetManagersAndShortTick(t *testing.T) {
	scripts := map[string]string{
		"switch":  BuildWinRTSwitchScript("USTB-Student 2"),
		"restore": BuildWinRTRestoreScript("USTB-Student 2"),
		"recover": BuildWinRTRecoverScript("USTB-Student 2"),
	}
	for name, script := range scripts {
		if !strings.Contains(script, "foreach ($m in $heatMgrs)") {
			t.Errorf("%s: Get-HeatState must iterate the cached target managers", name)
		}
		if !strings.Contains(script, "Start-Sleep -Milliseconds 200") {
			t.Errorf("%s: Wait-Heat tick must be 200 ms", name)
		}
		if strings.Contains(script, "Start-Sleep -Milliseconds 500") {
			t.Errorf("%s: old 500 ms tick must be gone", name)
		}
		if strings.Contains(script, "CreateFromConnectionProfile($p).TetheringOperationalState") {
			t.Errorf("%s: per-tick manager creation must be gone", name)
		}
		if strings.Contains(script, ".TetheringState") || !strings.Contains(script, "$m.TetheringOperationalState") {
			t.Errorf("%s: heat polling must read the real WinRT TetheringOperationalState member", name)
		}
		// 缓存的两个 manager 可能都不知道真实热点挂在另一条配置上：它们报 Off
		// 或读空时，在线网关必须仍把状态判成 On（见 Windows 行为测试；过渡态
		// 不在此列，保持原样返回）。
		if !strings.Contains(script, `if ($found -eq '' -or $found -eq 'Off') {`) ||
			!strings.Contains(script, "if (Test-HeatGateway) { return 'On' }") {
			t.Errorf("%s: live gateway evidence must override cached Off/unknown states", name)
		}
	}

	// 目标 manager：switch 缓存原上游与 TUN；restore/recover 缓存 TUN 与目标上游。
	for name, script := range scripts {
		if !strings.Contains(script, "$heatMgrs = @(") {
			t.Errorf("%s: script must build the target manager list", name)
		}
	}
	switchScript := scripts["switch"]
	for _, want := range []string{
		"$heatMgrs = @($origMgr, $tunMgr)",
		"$origMgr.StopTetheringAsync()",
		"Wait-Heat 'Down' 40",                                  // 40 * 200ms = 8s
		"Wait-Heat 'Up' 100",                                   // 100 * 200ms = 20s
		"Wait-Heat 'Up' 50",                                    // 50 * 200ms = 10s（回滚）
		"CreateFromConnectionProfile($p).StopTetheringAsync()", // 缓存 manager 不可用时的旧兜底
	} {
		if !strings.Contains(switchScript, want) {
			t.Errorf("winrt switch missing %q", want)
		}
	}
	tetherScript := scripts["restore"]
	for _, want := range []string{
		"$heatMgrs = @($tunMgr, $targetMgr)",
		"$tunMgr.StopTetheringAsync()",
		"Wait-Heat 'Down' 40", // 8s
		"Wait-Heat 'Up' 75",   // 75 * 200ms = 15s
	} {
		if !strings.Contains(tetherScript, want) {
			t.Errorf("winrt restore missing %q", want)
		}
	}
}

func TestBuildICSRestoreScriptPhaseOrder(t *testing.T) {
	sharing := []SharingSnapshot{
		{Name: "WLAN", Guid: "{AAA}", Enabled: true, Kind: "public"},
		{Name: "Hotspot", Guid: "{BBB}", Enabled: true, Kind: "private"},
	}
	script := BuildICSRestoreScript(sharing, TunDeviceName)
	firstDisable := strings.Index(script, "DisableSharing()")
	firstEnable0 := strings.Index(script, "EnableSharing(0)")
	firstEnable1 := strings.Index(script, "EnableSharing(1)")
	if firstDisable < 0 || firstEnable0 < 0 || firstEnable1 < 0 {
		t.Fatalf("missing phase markers in script:\n%s", script)
	}
	if firstDisable > firstEnable0 || firstDisable > firstEnable1 {
		t.Fatal("DisableSharing must run before any EnableSharing")
	}
	if firstEnable0 > firstEnable1 {
		t.Fatal("EnableSharing(0) (PUBLIC) must run before EnableSharing(1) (PRIVATE)")
	}
	// Props reads must happen inside the enumerate loop's try, not before it.
	if !strings.Contains(script, "try { $conns += ,@($c, $m.NetConnectionProps($c)") {
		t.Fatal("NetConnectionProps must be read inside the try block")
	}
}
