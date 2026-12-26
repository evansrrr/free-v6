package main

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

// Autostart is two cooperating pieces:
//
//  1. A Task Scheduler logon task ("FreeV6 Autostart", ONLOGON + HIGHEST)
//     really launches the desktop exe — elevated, so the helper can manage
//     the network; the task's embedded requireAdministrator manifest never
//     raises a UAC prompt at logon, and whether the main window shows is
//     decided solely by the 静默启动 setting at launch time. (A Run
//     entry pointing at the exe does prompt; when the logon-time consent
//     never shows, nothing starts while Task Manager still reports the entry
//     "enabled".)
//  2. An HKCU Run entry kept present for Task Manager's "Startup apps" tab —
//     where users view, disable and enable this autostart. The entry runs
//     helper --autostart, an asInvoker marker that exits immediately. The
//     real gate is StartupApproved\Run\FreeV6, which Task Manager's toggle
//     writes and which the task-launched desktop exe (--autostart) checks,
//     exiting when disabled. The task fires via its own logon trigger — no
//     requester, no UAC, no on-demand run permissions.
//
// The helper always runs elevated (sidecar of the requireAdministrator
// desktop app), which registering a HighestAvailable task requires.
const (
	autostartTaskName  = "FreeV6 Autostart"
	autostartRunKey    = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	autostartValueName = "FreeV6"
	// StartupApproved is written by Task Manager's enable/disable toggle; the
	// desktop exe reads it in task_manager_allows_autostart (main.rs).
	startupApprovedKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

// desktopExePath is where freev6-desktop.exe lives: FREEV6_ROOT is always the
// desktop exe's own directory (main.rs passes current_exe().parent()).
func desktopExePath(root string) string {
	return filepath.Join(root, "freev6-desktop.exe")
}

// Subprocess budgets: schtasks on domain-joined or AV-wrapped machines can
// hang for tens of seconds; without a timeout the caller (settings PUT) used
// to block forever. 15s/5s is generous for a healthy machine and short
// enough that a hung one fails the toggle instead of freezing the UI.
const (
	schtasksTimeout = 15 * time.Second
	regCmdTimeout   = 5 * time.Second
)

// runTimed runs a subprocess with a hard timeout and returns combined output.
// Timeout produces a Chinese error (the message lands in the settings PUT
// response and then in the user-visible log).
func runTimed(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Errorf("%s 执行超时，请检查安全软件是否拦截", name)
	}
	return out, err
}

// applyAutoStart registers the logon task and rewrites the Task Manager
// marker entry. The value name is the one older builds used for a direct-exe
// entry, so upgrades migrate in place and the two mechanisms can never
// double-launch. Both command lines are passed as single arguments (no
// shell), so quoted exe paths survive install dirs containing spaces.
// applyAutoStart 是变量而不是函数：单测需要在"保存设置"的副作用阶段插入
// 一次并发导入，验证最终写入仍按最新存储合并（R6-1）。生产路径只赋值一次。
var applyAutoStart = func(root string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("autostart is only supported on windows")
	}
	exe := desktopExePath(root)
	if _, err := os.Stat(exe); err != nil {
		return fmt.Errorf("开启自启失败：找不到 freev6-desktop.exe")
	}
	helper := filepath.Join(root, "freev6-helper.exe")
	if _, err := os.Stat(helper); err != nil {
		return fmt.Errorf("开启自启失败：找不到 freev6-helper.exe")
	}
	// /F replaces an existing task (also refreshes the path after updates
	// move the install dir). A failure surfaces to the PUT handler so the GUI
	// switch reverts instead of claiming a state that never took effect.
	if err := createLogonTask(exe); err != nil {
		return err
	}
	regOutput, regErr := runTimed(regCmdTimeout,
		"reg", "add", autostartRunKey,
		"/v", autostartValueName,
		"/t", "REG_SZ",
		"/d", fmt.Sprintf(`"%s" --autostart`, helper),
		"/f",
	)
	if regErr != nil {
		// Compensate for the partial state: without the marker entry there
		// would be nothing for Task Manager to show.
		_, _ = runTimed(regCmdTimeout, "schtasks", "/Delete", "/TN", autostartTaskName, "/F")
		return fmt.Errorf("开启自启失败：写入注册表出错（%s）", strings.TrimSpace(string(regOutput)))
	}
	return nil
}

// createLogonTask registers the ONLOGON task from Task Scheduler's own XML.
//
// `/TR ... /SC ONLOGON /RL HIGHEST` cannot express the settings that decide
// whether the task actually fires on the *next* logon, and its defaults are
// harmful in exactly the reported case — 免流 still running when the machine
// goes down:
//
//   - MultipleInstancesPolicy defaults to IgnoreNew. Shutting down with the
//     app alive (免流 running → 直接关机, not a tray 退出) kills the instance
//     without Task Scheduler recording the stop — Fast Startup makes it worse
//     by hibernating the Scheduler service instead of ending the instance.
//     The stale "instance already running" record then swallows the logon
//     trigger (0x41301, event 322 NEW_INSTANCE_IGNORED) and the app never
//     starts. Parallel starts a new instance regardless of the stale record;
//     the desktop shell's single-instance mutex already makes a real
//     duplicate a silent no-op.
//   - DisallowStartIfOnBatteries / StopIfGoingOnBatteries default to true, so
//     a laptop task is skipped at logon while unplugged.
//   - StartWhenAvailable defaults to false, which drops a logon start that
//     was delayed instead of running it late.
//   - ExecutionTimeLimit defaults to 72h — wrong for a tray-resident app that
//     is expected to live until the next shutdown.
//
// If the XML form is rejected (unresolvable user name, unusual policy), fall
// back to the /TR form so the switch still works and only the hardening is
// lost.
func createLogonTask(exe string) error {
	if user := currentWindowsUser(); user != "" {
		if path, writeErr := writeTaskXML(autostartTaskXML(exe, user)); writeErr != nil {
			fmt.Fprintf(os.Stderr, "helper: cannot stage autostart task XML: %v\n", writeErr)
		} else {
			output, createErr := runTimed(schtasksTimeout,
				"schtasks", "/Create", "/F", "/TN", autostartTaskName, "/XML", path,
			)
			_ = os.Remove(path)
			if createErr == nil {
				return nil
			}
			fmt.Fprintf(os.Stderr, "helper: autostart task XML rejected (%s); falling back to /TR\n",
				strings.TrimSpace(string(output)))
		}
	}
	output, err := runTimed(schtasksTimeout,
		"schtasks", "/Create", "/F",
		"/TN", autostartTaskName,
		"/TR", fmt.Sprintf(`"%s" --minimized --autostart`, exe),
		"/SC", "ONLOGON",
		"/RL", "HIGHEST",
	)
	if err != nil {
		return fmt.Errorf("开启自启失败：创建计划任务出错（%s）", strings.TrimSpace(string(output)))
	}
	return nil
}

// autostartTaskXML renders the task definition. The principal is the current
// interactive user (LogonType InteractiveToken), so the ONLOGON trigger fires
// only for the account that owns the install and the task can use the user's
// own token — no stored password, no UAC prompt.
func autostartTaskXML(exe, user string) string {
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	// Element order follows the Task Scheduler schema (Settings is a strict
	// sequence, not a set) and only the values that differ from the defaults
	// are spelled out — a rejected document would silently fall back to /TR.
	// The task URI is left out on purpose: /TN already fixes the path, and a
	// mismatching URI is one more way for schtasks to reject the document.
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Launches the freev6 shell at logon (elevated, no UAC prompt).</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%s</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>Parallel</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>--minimized --autostart</Arguments>
    </Exec>
  </Actions>
</Task>
`, escape.Replace(user), escape.Replace(user), escape.Replace(exe))
}

// writeTaskXML stages the definition in %TEMP%: schtasks /XML only accepts
// Unicode input, so the file is UTF-16LE with a BOM regardless of the API's
// UTF-8 strings. The caller removes it.
func writeTaskXML(document string) (string, error) {
	file, err := os.CreateTemp("", "freev6-autostart-*.xml")
	if err != nil {
		return "", err
	}
	units := utf16.Encode([]rune(document))
	data := make([]byte, 2+len(units)*2)
	data[0], data[1] = 0xFF, 0xFE
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[2+i*2:], unit)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

// currentWindowsUser returns DOMAIN\user for the elevated helper. Empty when
// the environment does not carry it (service-like contexts), which makes the
// caller use the /TR fallback.
func currentWindowsUser() string {
	user := os.Getenv("USERNAME")
	domain := os.Getenv("USERDOMAIN")
	switch {
	case user == "":
		return ""
	case domain == "":
		return user
	default:
		return domain + `\` + user
	}
}

// removeAutoStart 是变量而不是函数，理由同 applyAutoStart：用 reset/关闭自启
// 的单测需要注入替身，避免动到开发机上真实的任务计划。
// 它删除登录任务、Task Manager 标记项以及残留的启用/禁用状态；不存在的项
// 视为无操作。
var removeAutoStart = func() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	if autoStartEnabled() {
		output, err := runTimed(schtasksTimeout,
			"schtasks", "/Delete", "/TN", autostartTaskName, "/F",
		)
		if err != nil {
			return fmt.Errorf("关闭自启失败：删除计划任务出错（%s）", strings.TrimSpace(string(output)))
		}
	}
	// reg delete fails when the value is already gone — that is a no-op.
	_, _ = runTimed(regCmdTimeout, "reg", "delete", autostartRunKey, "/v", autostartValueName, "/f")
	// Drop the stale StartupApproved toggle so a later re-enable starts from
	// the default (enabled) state instead of inheriting an old disable.
	_, _ = runTimed(regCmdTimeout, "reg", "delete", startupApprovedKey, "/v", autostartValueName, "/f")
	return nil
}

// autoStartUpToDate reports whether the registered logon task and the HKCU Run
// marker already point at this install, so the startup replay can skip both
// schtasks and reg. Platform-specific (registry/task file); any uncertainty
// must return false so applyAutoStart runs (it is idempotent).
//
// Variable so tests can pin the answer without touching the real registry.
var autoStartUpToDate = autoStartConfigured

// taskDefinitionDocument is the subset of the Task Scheduler XML needed to
// decide whether a stored task still matches this install and can run. Element
// names are local (the default namespace is ignored by encoding/xml).
type taskDefinitionDocument struct {
	Triggers struct {
		LogonTriggers []struct {
			Enabled *string `xml:"Enabled"`
			UserId  string  `xml:"UserId"`
		} `xml:"LogonTrigger"`
	} `xml:"Triggers"`
	Principals struct {
		Principals []struct {
			UserId string `xml:"UserId"`
		} `xml:"Principal"`
	} `xml:"Principals"`
	Settings struct {
		Enabled *string `xml:"Enabled"`
	} `xml:"Settings"`
	Actions struct {
		Execs []struct {
			Command   string `xml:"Command"`
			Arguments string `xml:"Arguments"`
		} `xml:"Exec"`
	} `xml:"Actions"`
}

// taskBoolDefaultTrue applies the Task Scheduler schema default (true) when an
// Enabled element is absent. An explicit false/0 disables the task/trigger; an
// unexpected value fails closed so the caller rewrites the task.
func taskBoolDefaultTrue(value *string) bool {
	if value == nil {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(*value)) {
	case "", "true", "1":
		return true
	default:
		return false
	}
}

// taskDefinitionMatches checks the Task Scheduler definition (XML, any
// encoding already decoded) for an enabled task with an enabled logon trigger
// for the current account that launches this exact desktop exe with
// --minimized --autostart. Both the trigger's UserId and the task principal's
// UserId must match user: a task left for another Windows account never fires
// for this user, so taking the skip path would leave autostart broken. Any
// doubt or parse failure returns false so the caller rewrites through
// applyAutoStart.
func taskDefinitionMatches(definition, exe, user string) bool {
	user = strings.Trim(strings.TrimSpace(user), `"`)
	if user == "" {
		return false
	}
	trimmed := strings.TrimSpace(definition)
	if strings.HasPrefix(trimmed, "<?xml") {
		if end := strings.Index(trimmed, "?>"); end >= 0 {
			trimmed = trimmed[end+2:]
		}
	}
	var doc taskDefinitionDocument
	if err := xml.Unmarshal([]byte(trimmed), &doc); err != nil {
		return false
	}
	// Task-level Settings/Enabled defaults to true when absent. A disabled
	// task (Task Manager toggle / schtasks /Change /DISABLE) must not take the
	// startup fast path even when the command and Run marker still match.
	if !taskBoolDefaultTrue(doc.Settings.Enabled) {
		return false
	}
	hasEnabledLogon := false
	for _, trigger := range doc.Triggers.LogonTriggers {
		if taskBoolDefaultTrue(trigger.Enabled) && sameAccountName(trigger.UserId, user) {
			hasEnabledLogon = true
			break
		}
	}
	if !hasEnabledLogon {
		return false
	}
	hasMatchingPrincipal := false
	for _, principal := range doc.Principals.Principals {
		if sameAccountName(principal.UserId, user) {
			hasMatchingPrincipal = true
			break
		}
	}
	if !hasMatchingPrincipal {
		return false
	}
	wantExe := strings.Trim(strings.TrimSpace(exe), `"`)
	for _, exec := range doc.Actions.Execs {
		command := strings.Trim(strings.TrimSpace(exec.Command), `"`)
		if !strings.EqualFold(command, wantExe) {
			continue
		}
		hasMinimized, hasAutostart := false, false
		for _, arg := range strings.Fields(exec.Arguments) {
			switch arg {
			case "--minimized":
				hasMinimized = true
			case "--autostart":
				hasAutostart = true
			}
		}
		if hasMinimized && hasAutostart {
			return true
		}
	}
	return false
}

// sameAccountName compares Windows account names the way Task Scheduler stores
// them: whitespace/quotes trimmed, case-insensitive. Empty or unknown values
// never match.
func sameAccountName(a, b string) bool {
	a = strings.Trim(strings.TrimSpace(a), `"`)
	b = strings.Trim(strings.TrimSpace(b), `"`)
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// decodeTaskFile decodes the Task Scheduler task file. It is UTF-16LE with a
// BOM on Windows; plain UTF-8 is returned as-is so a hand-written/legacy file
// still fails closed via taskDefinitionMatches instead of panicking.
func decodeTaskFile(data []byte) string {
	if len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE {
		units := make([]uint16, (len(data)-2)/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(data[2+i*2:])
		}
		return string(utf16.Decode(units))
	}
	return string(data)
}

// startAutoStartReapply 在 API 监听建立之后调度启动自启重放，并立即返回：
// schtasks/reg 在域控机或被安全软件拦截的机器上可以等数秒，这段等待以前
// 挡在 listen 前面，就是启动 lag 的长尾（实测 p90 3 s、max 6 s）。
// 调度与退出路径的 waitAutoStartReplay 共用 replayMu，退出开始后不会再拉起
// 新的重放。
func (h *helper) startAutoStartReapply() {
	h.replayMu.Lock()
	if h.replayClosed {
		h.replayMu.Unlock()
		return
	}
	h.replayWG.Add(1)
	h.replayMu.Unlock()
	go func() {
		defer h.replayWG.Done()
		h.reapplyAutoStartOnStartup()
	}()
}

// waitAutoStartReplay 关闭重放调度并等待在途重放结束（最多 budget；<=0 表示
// 无限等待）。退出路径在 os.Exit 前调用，避免 applyAutoStart 在 schtasks
// 建任务与 reg 写 Run 标记之间被截断。
func (h *helper) waitAutoStartReplay(budget time.Duration) {
	h.replayMu.Lock()
	h.replayClosed = true
	h.replayMu.Unlock()
	done := make(chan struct{})
	go func() {
		h.replayWG.Wait()
		close(done)
	}()
	if budget <= 0 {
		<-done
		return
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// reapplyAutoStartOnStartup 重放登录任务与 Task Manager 标记，让更新换目录
// 后的任务路径保持最新。它与 PUT /settings、resetSettings 的自启副作用共用
// settingsPutMu，避免并发写任务计划；拿到锁后重新读取 AutoStart，保证"启动
// 时读到 true，用户随即关掉开关"时不会被这次延迟重放重新打开。
//
// 重放可能在锁内跑 schtasks/reg 数秒（最坏高于前端 /settings 的 10s 截止）。
// settingsReplayActive 在任何等待/持锁期间为 true：交互式保存据此直接返回
// 503 autostart-busy，而不是排到前端超时后仍在后台完成副作用和落盘。
func (h *helper) reapplyAutoStartOnStartup() {
	h.settingsReplayActive.Store(true)
	if settingsPutWaitHook != nil {
		settingsPutWaitHook()
	}
	h.settingsPutMu.Lock()
	defer h.settingsPutMu.Unlock()
	// 先清标记再解锁（defer LIFO）：锁一释放，交互式保存就不会再看到过期的
	// busy；期间它们要么已经拿到 busy，要么会在获得锁后执行。
	defer h.settingsReplayActive.Store(false)
	current, err := h.loadSettings()
	if err != nil || !current.AutoStart || shutdownStarted() {
		return
	}
	// 升级搬目录/首次开启后这里必须重写；但只要任务+Run 标记已指向当前
	// 安装，就跳过两个子进程（也避免 settingsPutMu 上出现无谓的 busy 窗口）。
	if autoStartUpToDate(h.root) {
		fmt.Fprintf(os.Stderr, "helper: autostart re-apply skipped (already current)\n")
		return
	}
	started := time.Now()
	if syncErr := applyAutoStart(h.root); syncErr != nil {
		fmt.Fprintf(os.Stderr, "autostart re-apply failed: %v\n", syncErr)
		return
	}
	fmt.Fprintf(os.Stderr, "helper: autostart re-apply (background) took=%v\n", time.Since(started).Round(time.Millisecond))
}

// autoStartEnabled reports whether the logon task exists. schtasks exits
// non-zero when it doesn't — locale-independent, no message parsing.
// Bounded: a hung schtasks must not stall startup or the settings GET.
func autoStartEnabled() bool {
	if runtime.GOOS != "windows" {
		return false
	}
	_, err := runTimed(schtasksTimeout, "schtasks", "/Query", "/TN", autostartTaskName)
	return err == nil
}
