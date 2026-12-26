package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"
)

func encodeTaskUTF16(document string) []byte {
	units := utf16.Encode([]rune(document))
	data := make([]byte, 2+len(units)*2)
	data[0], data[1] = 0xFF, 0xFE
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[2+i*2:], unit)
	}
	return data
}

func TestTaskDefinitionMatchesCurrentInstall(t *testing.T) {
	exe := `D:\app\FreeV6\freev6-desktop.exe`
	user := `PC\user`
	definition := autostartTaskXML(exe, user)
	if !taskDefinitionMatches(definition, exe, user) {
		t.Fatal("fresh task XML must match the install it was rendered for")
	}
	// Windows paths are case-insensitive and Task Scheduler may normalize case.
	if !taskDefinitionMatches(definition, `d:\APP\freev6\FREEV6-DESKTOP.EXE`, user) {
		t.Fatal("command match should be case-insensitive")
	}
	if taskDefinitionMatches(definition, `D:\other\freev6-desktop.exe`, user) {
		t.Fatal("different install dir must not match")
	}
	if taskDefinitionMatches(`<Task><Actions><Exec><Command>D:\app\FreeV6\freev6-desktop.exe</Command></Exec></Actions></Task>`, exe, user) {
		t.Fatal("missing logon trigger/arguments must fall back to a rewrite")
	}
}

// 任务属于其它 Windows 账号时，当前账号的登录触发器永远不会触发；必须回退
// 重写，不能因为任务/触发器处于启用状态就误判为「已是最新」。
func TestTaskDefinitionMatchesRequiresCurrentAccount(t *testing.T) {
	exe := `D:\app\FreeV6\freev6-desktop.exe`
	user := `PC\user`
	definition := autostartTaskXML(exe, user)
	if !taskDefinitionMatches(definition, exe, `pc\USER`) {
		t.Fatal("account match should be case-insensitive")
	}
	if taskDefinitionMatches(definition, exe, `PC\other`) {
		t.Fatal("task for another account must not take the fast path")
	}
	if taskDefinitionMatches(definition, exe, ``) {
		t.Fatal("unknown current account must fail closed")
	}
	// 登录触发器换成别的账号、主体仍是当前账号：同样不能跳过重写。
	wrongTrigger := strings.Replace(definition, `<Enabled>true</Enabled>`+"\n"+`      <UserId>PC\user</UserId>`, `<Enabled>true</Enabled>`+"\n"+`      <UserId>PC\other</UserId>`, 1)
	if wrongTrigger == definition || taskDefinitionMatches(wrongTrigger, exe, user) {
		t.Fatal("logon trigger for another account must not match")
	}
	// 主体换成别的账号、触发器仍是当前账号：同样不能跳过重写。
	wrongPrincipal := strings.Replace(definition, `<Principal id="Author">`+"\n"+`      <UserId>PC\user</UserId>`, `<Principal id="Author">`+"\n"+`      <UserId>PC\other</UserId>`, 1)
	if wrongPrincipal == definition || taskDefinitionMatches(wrongPrincipal, exe, user) {
		t.Fatal("task principal for another account must not match")
	}
	missingIdentity := strings.ReplaceAll(definition, `<UserId>PC\user</UserId>`, ``)
	if taskDefinitionMatches(missingIdentity, exe, user) {
		t.Fatal("task without account identity must fail closed")
	}
}

// 存在但被禁用的任务/登录触发器不能再走「已是最新」快路径；缺省 Enabled
// （schema 默认 true）仍应命中。
func TestTaskDefinitionMatchesRespectsEnabledStates(t *testing.T) {
	exe := `D:\app\FreeV6\freev6-desktop.exe`
	user := `PC\user`
	base := autostartTaskXML(exe, user)
	if !taskDefinitionMatches(base, exe, user) {
		t.Fatal("default task with absent Enabled fields must match")
	}

	disabledTask := strings.Replace(base, "<Settings>", "<Settings>\n    <Enabled>false</Enabled>", 1)
	if disabledTask == base || taskDefinitionMatches(disabledTask, exe, user) {
		t.Fatal("disabled task (Settings/Enabled=false) must not take the fast path")
	}
	disabledTrigger := strings.Replace(base, "<LogonTrigger>\n      <Enabled>true</Enabled>", "<LogonTrigger>\n      <Enabled>false</Enabled>", 1)
	if disabledTrigger == base || taskDefinitionMatches(disabledTrigger, exe, user) {
		t.Fatal("disabled logon trigger must not take the fast path")
	}
	explicitTrue := strings.Replace(base, "<Settings>", "<Settings>\n    <Enabled>true</Enabled>", 1)
	if explicitTrue == base || !taskDefinitionMatches(explicitTrue, exe, user) {
		t.Fatal("explicit Enabled=true task should still match")
	}
}

func TestTaskDefinitionMatchesEscapesXML(t *testing.T) {
	exe := `D:\A & B\freev6-desktop.exe`
	user := `PC\user`
	definition := autostartTaskXML(exe, user)
	if !taskDefinitionMatches(definition, exe, user) {
		t.Fatal("XML-escaped install path should match")
	}
}

func TestDecodeTaskFileHandlesUTF16AndPlainText(t *testing.T) {
	document := `<Task><Triggers><LogonTrigger/></Triggers></Task>`
	if got := decodeTaskFile(encodeTaskUTF16(document)); got != document {
		t.Fatalf("UTF-16 task file decoded to %q, want %q", got, document)
	}
	if got := decodeTaskFile([]byte(document)); got != document {
		t.Fatalf("plain task file decoded to %q, want %q", got, document)
	}
	if got := decodeTaskFile(nil); got != "" {
		t.Fatalf("empty task file must decode to empty string, got %q", got)
	}
}
