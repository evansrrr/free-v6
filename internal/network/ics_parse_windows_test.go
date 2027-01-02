//go:build windows

package network

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 手写的多行脚本（切换/还原/恢复/探测）必须能通过解析器 —— 语法错误只会在
// 真机执行到那一刻才暴露（热点共享现场故障代价高），这里提前拦。只解析不
// 执行：真实执行会重启系统热点，测试绝不允许。
//
// ⚠️ 写 .ps1 必须带 UTF-8 BOM：Windows PowerShell 5.1 的 ParseFile 对
// 无 BOM 文件按系统 ANSI 代码页解码 —— 中文开发机(936/65001)能过，GitHub
// CI 英文 runner(1252) 会把中文注释/字符串解成乱码并连锁报引号错误
// （CI 实测：Unexpected token '¹ç½‘å…³...'）。BOM 让任何代码页都按 UTF-8。
// 真实运行不受影响：helper 走 -Command 命令行参数，无文件解码环节。
func TestWinRTPowerShellScriptsParse(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	scripts := map[string]string{
		"switch":  BuildWinRTSwitchScript("WLAN"),
		"restore": BuildWinRTRestoreScript("WLAN"),
		"recover": BuildWinRTRecoverScript("WLAN"),
		"probe":   BuildWinRTProfileProbeScript(),
	}
	for name, script := range scripts {
		file := filepath.Join(t.TempDir(), name+".ps1")
		if err := os.WriteFile(file, append([]byte(utf8BOM), script...), 0o600); err != nil {
			t.Fatal(err)
		}
		check := fmt.Sprintf(
			"$errs=$null; [void][System.Management.Automation.Language.Parser]::ParseFile('%s',[ref]$null,[ref]$errs); if ($errs.Count -gt 0) { $errs | ForEach-Object { $_.Message }; exit 1 }",
			file)
		output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", check).CombinedOutput()
		if err != nil {
			t.Fatalf("%s script has syntax errors: %v\n%s\n--- script ---\n%s", name, err, output, script)
		}
	}
}

// TestWinRTHeatHelpersTreatOnlineGatewayAsRunningHotspot 只执行共享判定函数
// （winRTHeatHelpers）：manager 是内存假对象，Get-NetIPAddress 被同名函数替代，
// 不执行切换/还原脚本，不读取真实网卡，也不触碰任何 tethering 状态。
//
// 回归：缓存的两个 manager 只覆盖本次切换涉及的连接配置。真实热点挂在另一条
// 配置上时两者都报 Off，旧判定会让 Test-HeatUp 忽略活着的网关 —— 切换
// preflight 拒绝可恢复的热点、还原报 not-running 而不拉起。在线网关必须覆盖
// 缓存的 Off/读空；同时缓存 On 的常快路径不能退回去查网关，单独读到 InTransition
// 等过渡态或 Unknown 时也不查网关、不被改写，真正关闭时仍要能让 Test-HeatDown 成立。
func TestWinRTHeatHelpersTreatOnlineGatewayAsRunningHotspot(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	harness := `
$ErrorActionPreference = 'Stop'
$gateway = ` + psQuote(DefaultHotspotGateway) + `
$script:FakeGatewayOnline = $false
$script:GatewayProbes = 0
function Get-NetIPAddress {
  [CmdletBinding()]
  param([string]$AddressFamily)
  $script:GatewayProbes++
  if ($script:FakeGatewayOnline) {
    [pscustomobject]@{ IPAddress = $gateway }
  }
}
` + winRTHeatHelpers + `
function Invoke-HeatCase {
  param([string]$Name, [object[]]$States, [bool]$Online)
  $script:FakeGatewayOnline = $Online
  $script:GatewayProbes = 0
  $heatMgrs = @()
  foreach ($state in $States) {
    if ($null -eq $state) { $heatMgrs += $null }
    else { $heatMgrs += [pscustomobject]@{ TetheringOperationalState = [string]$state } }
  }
  $st = [string](Get-HeatState)
  $up = [bool](Test-HeatUp)
  $down = [bool](Test-HeatDown)
  $settled = Get-SettledHeatState
  $isSettled = ($null -ne $settled)
  $settledLabel = '<null>'
  if ($isSettled) { $settledLabel = [string]$settled }
  if ($isSettled -and [string]$settled -eq '') { $settledLabel = '<empty>' }
  Write-Output ($Name + '|' + $st + '|' + $up + '|' + $down + '|' + $script:GatewayProbes + '|' + $isSettled + '|' + $settledLabel)
}
Invoke-HeatCase 'cached-on' @('On', 'Off') $false
Invoke-HeatCase 'second-cached-on' @('Off', 'On') $false
Invoke-HeatCase 'cached-off-live-gateway' @('Off', 'Off') $true
Invoke-HeatCase 'mixed-cached-off-live-gateway' @('Off', $null) $true
Invoke-HeatCase 'cached-off-no-gateway' @('Off', 'Off') $false
Invoke-HeatCase 'unknown-cached-live-gateway' @($null, $null) $true
Invoke-HeatCase 'unknown-cached-no-gateway' @($null, $null) $false
Invoke-HeatCase 'transitional-no-gateway' @('InTransition', 'Off') $false
Invoke-HeatCase 'transitional-live-gateway' @('InTransition', 'Off') $true
Invoke-HeatCase 'unknown-live-gateway' @('Unknown', 'Off') $true
Invoke-HeatCase 'transitional-with-cached-on-live-gateway' @('InTransition', 'On') $true
Invoke-HeatCase 'mix-off-and-in-transition-live-gateway' @('Off', 'InTransition') $true
`
	file := filepath.Join(t.TempDir(), "heat-helpers.ps1")
	if err := os.WriteFile(file, append([]byte(utf8BOM), harness...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(
		"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("heat helper harness failed: %v\n%s\n--- harness ---\n%s", err, output, harness)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
	type expectation struct {
		state    string
		up, down bool
		probe    string // "never": no gateway probe; "used": gateway was consulted
		// settled 是 Get-SettledHeatState 的返回值：只有 On、Off（以及读空且
		// 网关也离线的确认关闭空串）算落定，且返回值就是它读到的那次观测；
		// InTransition/Unknown 返回 $null（未落定）。
		settled bool
		stateOf string // settled 时 Get-SettledHeatState 返回的字符串，'<empty>' 表示已落定的空串
	}
	want := map[string]expectation{
		"cached-on":                     {"On", true, false, "never", true, "On"},
		"second-cached-on":              {"On", true, false, "never", true, "On"},
		"cached-off-live-gateway":       {"On", true, false, "used", true, "On"},
		"mixed-cached-off-live-gateway": {"On", true, false, "used", true, "On"},
		"cached-off-no-gateway":         {"Off", false, true, "used", true, "Off"},
		"unknown-cached-live-gateway":   {"On", true, false, "used", true, "On"},
		"unknown-cached-no-gateway":     {"", false, true, "used", true, "<empty>"},
		"transitional-no-gateway":       {"InTransition", false, false, "never", false, "<null>"},
		"transitional-live-gateway":     {"InTransition", false, false, "never", false, "<null>"},
		"unknown-live-gateway":          {"Unknown", false, false, "never", false, "<null>"},
		// 任一缓存候选报 On 旧逻辑就返回 On，即使另一个候选仍在 InTransition。
		"transitional-with-cached-on-live-gateway": {"On", true, false, "never", true, "On"},
		// 首读到的非空状态是 Off、第二个候选还在 InTransition：Off 组仍受网关证据约束。
		"mix-off-and-in-transition-live-gateway": {"On", true, false, "used", true, "On"},
	}
	if len(lines) != len(want) {
		t.Fatalf("expected %d heat helper results, got %d:\n%s\n--- harness ---\n%s", len(want), len(lines), output, harness)
	}
	seen := 0
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 7 {
			t.Fatalf("malformed heat helper result %q", line)
		}
		name, state, up, down := parts[0], parts[1], parts[2], parts[3]
		expected, ok := want[name]
		if !ok {
			t.Fatalf("unexpected heat helper case %q", name)
		}
		seen++
		gotUp, upErr := strconv.ParseBool(strings.ToLower(up))
		gotDown, downErr := strconv.ParseBool(strings.ToLower(down))
		gotSettled, settledErr := strconv.ParseBool(strings.ToLower(parts[5]))
		if upErr != nil || downErr != nil || settledErr != nil {
			t.Fatalf("%s: non-boolean result up=%q down=%q settled=%q", name, up, down, parts[5])
		}
		observed, observedSettled := "", parts[6] != "<null>"
		if observedSettled && parts[6] != "<empty>" {
			observed = parts[6]
		}
		if state != expected.state || gotUp != expected.up || gotDown != expected.down || gotSettled != expected.settled || parts[6] != expected.stateOf {
			t.Errorf("%s: got state=%q up=%t down=%t settled=%t observed=%q, want state=%q up=%t down=%t settled=%t observed=%q", name, state, gotUp, gotDown, gotSettled, parts[6], expected.state, expected.up, expected.down, expected.settled, expected.stateOf)
		}
		// 落定后的返回值必须是等待亲自读到的那次观测，调用方据此分类，
		// 不能再独立重读：On → 'On'、Off → 'Off'、确认关闭空串 → ''。
		if observedSettled != expected.settled {
			t.Errorf("%s: observedSettled=%t but want settled=%t", name, observedSettled, expected.settled)
		}
		if expected.settled && observed != expected.state {
			t.Errorf("%s: Get-SettledHeatState returned %q, want the observed state %q", name, observed, expected.state)
		}
		probes, convErr := strconv.Atoi(parts[4])
		if convErr != nil {
			t.Fatalf("%s: bad gateway probe count %q: %v", name, parts[4], convErr)
		}
		switch expected.probe {
		case "never":
			if probes != 0 {
				t.Errorf("%s: this state must be decided without probing the gateway, got %d probes", name, probes)
			}
		case "used":
			if probes == 0 {
				t.Errorf("%s: gateway probe was never consulted", name)
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("expected %d heat helper cases, saw %d", len(want), seen)
	}
}

// TestWinRTSettledWaitRetainsTransitionalStateUntilStable 只执行 winRTHeatHelpers
// 里的 Get-SettledHeatState / Wait-HeatSettled：假 manager 的
// TetheringOperationalState 由同名 Start-Sleep 在每次 tick 后推进，
// Get-NetIPAddress 被内存桩替代。不执行还原/恢复脚本，也不触碰任何真实
// tethering 状态。
//
// 回归（CodeRabbit 第二轮）：还原脚本原先直接 `$up = Test-HeatUp`，过渡态 /
// Unknown 时 Test-HeatUp 为 false，被当成「热点本就关着」（not-running），
// RestoreWinRT 返回 nil → cleanup 删掉自愈快照。现在必须等状态落定；等待期间
// 过渡态/Unknown 不查网关、不改写，超时返回 $null 并由调用方报错。
//
// 回归（CodeRabbit 第三轮）：Wait-HeatSettled 必须把让它落定的那次观测返回
// 给调用方分类。原先只返回 bool，还原脚本随后再调 Test-HeatUp 重读：第一次
// On 落定、第二次变成 InTransition/Unknown 时会报 not-running 并假成功。
func TestWinRTSettledWaitRetainsTransitionalStateUntilStable(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	harness := `
$ErrorActionPreference = 'Stop'
$gateway = ` + psQuote(DefaultHotspotGateway) + `
$script:FakeGatewayOnline = $false
$script:GatewayProbes = 0
$script:Sleeps = 0
$script:SleptMs = 0
$script:Sequence = @('On')
$script:Manager = $null
$script:heatMgrs = @()
function Get-NetIPAddress {
  [CmdletBinding()]
  param([string]$AddressFamily)
  $script:GatewayProbes++
  if ($script:FakeGatewayOnline) {
    [pscustomobject]@{ IPAddress = $gateway }
  }
}
function Start-Sleep {
  param([int]$Milliseconds)
  $script:Sleeps++
  $script:SleptMs += $Milliseconds
  $idx = [Math]::Min($script:Sleeps, $script:Sequence.Count - 1)
  $script:Manager.TetheringOperationalState = $script:Sequence[$idx]
}
` + winRTHeatHelpers + `
function Invoke-WaitCase {
  param([string]$Name, [object[]]$States, [bool]$Online, [int]$Ticks)
  $script:FakeGatewayOnline = $Online
  $script:GatewayProbes = 0
  $script:Sleeps = 0
  $script:SleptMs = 0
  $script:Sequence = @($States)
  $script:Manager = [pscustomobject]@{ TetheringOperationalState = $script:Sequence[0] }
  $script:heatMgrs = @($script:Manager)
  $observed = Wait-HeatSettled $Ticks
  $probesDuringWait = $script:GatewayProbes
  $final = [string](Get-HeatState)
  $isNull = ($null -eq $observed)
  $observedLabel = '<null>'
  if (-not $isNull) { $observedLabel = [string]$observed }
  if ((-not $isNull) -and [string]$observed -eq '') { $observedLabel = '<empty>' }
  Write-Output ($Name + '|' + $isNull + '|' + $script:Sleeps + '|' + $script:SleptMs + '|' + $final + '|' + $probesDuringWait + '|' + $observedLabel)
}
# States[0] 是首次读取看到的值；每次 sleep 后推进一格，末项保持。
Invoke-WaitCase 'settled-on-immediate' @('On') $false 5
Invoke-WaitCase 'settled-off-immediate' @('Off') $false 5
Invoke-WaitCase 'blank-gateway-offline-is-settled' @($null) $false 5
Invoke-WaitCase 'blank-gateway-online-is-on' @($null) $true 5
Invoke-WaitCase 'transition-then-off' @('InTransition', 'InTransition', 'Off') $true 5
Invoke-WaitCase 'transition-then-on' @('InTransition', 'On') $true 5
Invoke-WaitCase 'unknown-then-off' @('Unknown', 'Off') $true 5
Invoke-WaitCase 'transition-never-settles' @('InTransition') $true 4
Invoke-WaitCase 'unknown-never-settles' @('Unknown') $true 3
Invoke-WaitCase 'future-state-never-settles' @('Paused') $true 2
Invoke-WaitCase 'zero-ticks-does-not-sleep' @('InTransition', 'Off') $false 0
`
	file := filepath.Join(t.TempDir(), "heat-settled.ps1")
	if err := os.WriteFile(file, append([]byte(utf8BOM), harness...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(
		"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("settled wait harness failed: %v\n%s\n--- harness ---\n%s", err, output, harness)
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
	type expectation struct {
		settled  bool   // false 表示等待超时返回 $null
		sleeps   int    // Wait-HeatSettled 期间的 sleep 次数
		final    string // 等待结束后再读一次 Get-HeatState 的结果（可能已变化）
		probes   int    // 只在 Wait-HeatSettled 期间统计；尾部的 Get-HeatState 不计入
		observed string // Wait-HeatSettled 返回的落定观测；settled 为 false 时必须是 $null
	}
	want := map[string]expectation{
		"settled-on-immediate":             {true, 0, "On", 0, "On"},
		"settled-off-immediate":            {true, 0, "Off", 1, "Off"},
		"blank-gateway-offline-is-settled": {true, 0, "", 1, ""},
		"blank-gateway-online-is-on":       {true, 0, "On", 1, "On"},
		// 过渡态开始不查网关；落定 Off 后网关在线仍是热点活着的证据 → On。
		"transition-then-off": {true, 2, "On", 1, "On"},
		"transition-then-on":  {true, 1, "On", 0, "On"},
		"unknown-then-off":    {true, 1, "On", 1, "On"},
		// 关键回归：网关再亮也不能把过渡态/Unknown 改写成 On 或当成已关闭。
		"transition-never-settles": {false, 4, "InTransition", 0, ""},
		"unknown-never-settles":    {false, 3, "Unknown", 0, ""},
		// 不认识的未来状态同样未定，不猜、不查网关、不当作 Off。
		"future-state-never-settles": {false, 2, "Paused", 0, ""},
		"zero-ticks-does-not-sleep":  {false, 0, "InTransition", 0, ""},
	}
	if len(lines) != len(want) {
		t.Fatalf("expected %d settled wait results, got %d:\n%s", len(want), len(lines), output)
	}
	seen := 0
	for _, line := range lines {
		parts := strings.Split(line, "|")
		if len(parts) != 7 {
			t.Fatalf("malformed settled wait result %q", line)
		}
		name, final := parts[0], parts[4]
		expected, ok := want[name]
		if !ok {
			t.Fatalf("unexpected settled wait case %q", name)
		}
		seen++
		// null 表示等待超时（没有落定观测）；已落定的空串是独立的值，不是超时。
		gotNull, nullErr := strconv.ParseBool(strings.ToLower(parts[1]))
		gotSettled := !gotNull
		sleeps, sleepsErr := strconv.Atoi(parts[2])
		sleptMs, msErr := strconv.Atoi(parts[3])
		probes, probesErr := strconv.Atoi(parts[5])
		if nullErr != nil || sleepsErr != nil || msErr != nil || probesErr != nil {
			t.Fatalf("%s: malformed numeric result %q", name, line)
		}
		if gotSettled != expected.settled || sleeps != expected.sleeps || final != expected.final || probes != expected.probes {
			t.Errorf("%s: got settled=%t sleeps=%d final=%q probes=%d, want settled=%t sleeps=%d final=%q probes=%d",
				name, gotSettled, sleeps, final, probes, expected.settled, expected.sleeps, expected.final, expected.probes)
		}
		// 返回给调用方的必须是等待亲自读到的那次落定观测（第三轮回归：
		// 原先只返回 bool 并丢弃观测）；超时是 $null，已落定读空是空串 ——
		// 两者必须可区分。
		wantObserved := "<null>"
		if expected.settled {
			wantObserved = expected.observed
			if expected.observed == "" {
				wantObserved = "<empty>"
			}
		}
		if parts[6] != wantObserved {
			t.Errorf("%s: Wait-HeatSettled returned %q, want %q", name, parts[6], wantObserved)
		}
		if sleptMs != sleeps*200 {
			t.Errorf("%s: waited %d ms over %d sleeps, want 200 ms per tick", name, sleptMs, sleeps)
		}
	}
	if seen != len(want) {
		t.Fatalf("expected %d settled wait cases, saw %d", len(want), seen)
	}
}

// settledDecisionBlock 从真实的还原/恢复脚本里截出落定判定块：从 `$up = $false`
// 开始，到 not-running 赋值（仅还原有）之后、按 $reason 决定是否动作的
// `if ($reason -eq ”) {` 之前。只含赋值与 if，不触碰 WinRT。
func settledDecisionBlock(t *testing.T, script string) string {
	t.Helper()
	const startMarker = "$up = $false\n"
	const endMarker = "if ($reason -eq '') {\n  if ($orig"
	start := strings.Index(script, startMarker)
	end := strings.Index(script, endMarker)
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("cannot locate settled decision block (start=%d end=%d)", start, end)
	}
	block := script[start:end]
	if !strings.Contains(block, "Wait-HeatSettled 75") {
		t.Fatalf("settled decision block does not contain the settled wait:\n%s", block)
	}
	return block
}

// TestWinRTSettledDecisionClassifiesObservedState 只执行 BuildWinRTRestoreScript /
// BuildWinRTRecoverScript 里真正的落定判定块，用内存桩替代 Wait-HeatSettled、
// Get-HeatState 与 Test-HeatUp。不执行脚本其余部分，不触碰 WinRT 或真实
// tethering 状态。
//
// 回归（CodeRabbit 第三轮）：判定必须只分类 Wait-HeatSettled 返回的那次落定
// 观测。桩把「等待之后的状态」设为另一个（可能未落定的）值：判定若像旧代码
// 那样再调 Test-HeatUp 重读，桩直接抛错。第一次落定在 On、随后变成
// InTransition/Unknown（或已关）时仍按「在跑」处理，还原走停止+重绑而不是
// not-running 假成功；恢复同样按在跑处理，不能跳过解绑直接 start。Off 与
// 确认关闭的空串行为不变（还原 not-running，恢复照常拉起）；只有等待超时
// （$null）才写 indeterminate，由调用方报错并保留快照；诊断里的重读不参与
// 分类。
func TestWinRTSettledDecisionClassifiesObservedState(t *testing.T) {
	const utf8BOM = "\xef\xbb\xbf"
	type decisionCase struct {
		name            string
		observed, later string // '<null>' 表示超时 $null，'<empty>' 表示落定读空 ''
		wantUp          bool
		wantReason      string
	}
	const (
		unsettledInTransition = "indeterminate (final: InTransition)"
		unsettledUnknown      = "indeterminate (final: Unknown)"
	)
	restoreCases := []decisionCase{
		// 第三轮核心回归：落定读到 On，之后（旧代码独立重读时）已滑入过渡态/未知。
		{name: "on-then-in-transition-was-running", observed: "On", later: "InTransition", wantUp: true},
		{name: "on-then-unknown-was-running", observed: "On", later: "Unknown", wantUp: true},
		{name: "on-then-off-was-running", observed: "On", later: "Off", wantUp: true},
		{name: "on-stable-is-running", observed: "On", later: "On", wantUp: true},
		// 已确认落定关闭的行为不变。
		{name: "off-confirmed-is-not-running", observed: "Off", later: "Off", wantUp: false, wantReason: "not-running"},
		{name: "off-then-on-was-confirmed-off", observed: "Off", later: "On", wantUp: false, wantReason: "not-running"},
		{name: "blank-offline-confirmed-is-not-running", observed: "<empty>", later: "Off", wantUp: false, wantReason: "not-running"},
		{name: "blank-offline-then-transition-was-confirmed-off", observed: "<empty>", later: "InTransition", wantUp: false, wantReason: "not-running"},
		// 等待超时只能是不确定的失败，最终重读只进诊断文案，不能洗成 not-running。
		{name: "timeout-in-transition-is-indeterminate", observed: "<null>", later: "InTransition", wantUp: false, wantReason: unsettledInTransition},
		{name: "timeout-unknown-is-indeterminate", observed: "<null>", later: "Unknown", wantUp: false, wantReason: unsettledUnknown},
	}
	recoverCases := []decisionCase{
		{name: "on-then-in-transition-was-running", observed: "On", later: "InTransition", wantUp: true},
		{name: "on-then-unknown-was-running", observed: "On", later: "Unknown", wantUp: true},
		{name: "on-stable-is-running", observed: "On", later: "On", wantUp: true},
		// 恢复路径落定关闭时不需要先停，照常按原上游拉起。
		{name: "off-confirmed-is-startable", observed: "Off", later: "Off", wantUp: false},
		{name: "off-then-on-was-confirmed-off", observed: "Off", later: "On", wantUp: false},
		{name: "blank-offline-confirmed-is-startable", observed: "<empty>", later: "Off", wantUp: false},
		{name: "timeout-in-transition-is-indeterminate", observed: "<null>", later: "InTransition", wantUp: false, wantReason: unsettledInTransition},
		{name: "timeout-unknown-is-indeterminate", observed: "<null>", later: "Unknown", wantUp: false, wantReason: unsettledUnknown},
	}
	run := func(t *testing.T, script string, cases []decisionCase) {
		t.Helper()
		block := settledDecisionBlock(t, script)
		var harness strings.Builder
		harness.WriteString(`$ErrorActionPreference = 'Stop'
$script:Observed = $null
$script:LaterState = 'Off'
$script:StateReads = 0
$script:WaitTicks = -1
function Get-HeatState {
  $script:StateReads++
  return [string]$script:LaterState
}
function Test-HeatUp {
  throw 'settled decision must not re-read Test-HeatUp after Wait-HeatSettled'
}
function Wait-HeatSettled {
  param([int]$ticks)
  $script:WaitTicks = $ticks
  return $script:Observed
}
function Invoke-DecisionCase {
  param([string]$Name, [string]$ObservedLabel, [string]$Later)
  $script:StateReads = 0
  $script:WaitTicks = -1
  $script:LaterState = $Later
  if ($ObservedLabel -eq '<null>') { $script:Observed = $null }
  elseif ($ObservedLabel -eq '<empty>') { $script:Observed = '' }
  else { $script:Observed = $ObservedLabel }
  $reason = ''
`)
		harness.WriteString(block)
		harness.WriteString(`  Write-Output ($Name + '|' + [bool]$up + '|' + $reason + '|' + $script:StateReads + '|' + $script:WaitTicks)
}
`)
		for _, c := range cases {
			harness.WriteString("Invoke-DecisionCase " + psQuote(c.name) + " " + psQuote(c.observed) + " " + psQuote(c.later) + "\n")
		}
		file := filepath.Join(t.TempDir(), "heat-decision.ps1")
		if err := os.WriteFile(file, append([]byte(utf8BOM), harness.String()...), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := exec.Command(
			"powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", file,
		).CombinedOutput()
		if err != nil {
			t.Fatalf("settled decision harness failed: %v\n%s\n--- block ---\n%s", err, output, block)
		}
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(output), "\r\n", "\n")), "\n")
		if len(lines) != len(cases) {
			t.Fatalf("expected %d settled decision results, got %d:\n%s\n--- block ---\n%s", len(cases), len(lines), output, block)
		}
		for i, line := range lines {
			c := cases[i]
			parts := strings.Split(line, "|")
			if len(parts) != 5 {
				t.Fatalf("%s: malformed settled decision result %q", c.name, line)
			}
			if parts[0] != c.name {
				t.Fatalf("decided case order mismatch: got %q, want %q", parts[0], c.name)
			}
			gotUp, upErr := strconv.ParseBool(strings.ToLower(parts[1]))
			gotReason := parts[2]
			reads, readsErr := strconv.Atoi(parts[3])
			ticks, ticksErr := strconv.Atoi(parts[4])
			if upErr != nil || readsErr != nil || ticksErr != nil {
				t.Fatalf("%s: malformed settled decision fields %q", c.name, line)
			}
			if gotUp != c.wantUp || gotReason != c.wantReason {
				t.Errorf("%s: got up=%t reason=%q, want up=%t reason=%q", c.name, gotUp, gotReason, c.wantUp, c.wantReason)
			}
			if ticks != 75 {
				t.Errorf("%s: Wait-HeatSettled called with %d ticks, want 75", c.name, ticks)
			}
			// 成功分支不得重读任何状态（Test-HeatUp 桩会抛错兜底）；
			// 超时分支只允许一次 Get-HeatState 拼诊断，且它不参与分类。
			wantReads := 0
			if c.observed == "<null>" {
				wantReads = 1
			}
			if reads != wantReads {
				t.Errorf("%s: state re-read %d times after the settled wait, want %d", c.name, reads, wantReads)
			}
		}
	}
	t.Run("restore", func(t *testing.T) { run(t, BuildWinRTRestoreScript("WLAN"), restoreCases) })
	t.Run("recover", func(t *testing.T) { run(t, BuildWinRTRecoverScript("WLAN"), recoverCases) })
}
