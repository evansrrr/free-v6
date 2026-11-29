; freev6 installer hooks — wired in via tauri.conf.json:
;   bundle.windows.nsis.installerHooks
;
; NSIS_HOOK_PREINSTALL runs at the top of Section Install, BEFORE the
; template's own CheckIfAppIsRunning and before the File copies. The stock
; check only knows freev6-desktop.exe, and both the stock path and custom
; hooks used to rely on process-name enumeration
; (nsis_tauri_utils::FindProcessCurrentUser), which cannot be trusted here:
;   - nsis-tauri-utils #59: get_sid returns a pointer into a freed buffer, so
;     FindProcessCurrentUser compares freed memory and can silently answer
;     "not running" while the app runs (v0.5.x, the era this bundler pins);
;   - the per-user installer is not elevated, while the app is: an elevated
;     instance of the same user is exactly what such enumeration gets wrong;
;   - the file lock that breaks NSIS's File copy is machine-wide, while the
;     check would only look at one user's processes.
; So the hooks probe what NSIS actually needs instead: each installed binary
; is opened for exclusive write (CreateFileW GENERIC_WRITE, share mode 0).
; A running image fails with a sharing/lock violation; a missing file (first
; install) counts as writable. This is elevation-, session- and locale-proof
; and needs no plugin beyond the stock System one.
;
; Interactive installs: remind the user to exit the app properly first (tray
; 退出 runs the quit flow that stops 免流 and the helper) and re-probe until
; the files are writable; cancel aborts with a clear message. A pure
; permission failure (access denied on both files, nothing locked) gets its
; own "run as administrator" advice instead of a misleading retry loop.
; Unattended installs (/S silent, /P passive) show no dialogs: they wait up
; to 15s for the lock to clear — the in-app updater already stopped the
; helper and the desktop exits right after spawning this installer — and
; then proceed with the stock behavior.

!macro FreeV6ProbeFileWritable PATH RETVAR
  ; GENERIC_WRITE (0x40000000), no sharing, OPEN_EXISTING (3). Handles are
  ; 32-bit significant even on x64 (documented for WoW64 interop), so the
  ; `i` output type captures them and INVALID_HANDLE_VALUE reads as -1.
  ; ?e pushes GetLastError onto the stack right after the call.
  System::Call 'kernel32::CreateFileW(p "${PATH}", i 0x40000000, i 0, p 0, i 3, i 0, p 0) i .R8 ?e'
  Pop $R9
  StrCpy ${RETVAR} 0
  ${If} $R8 = -1
    ${If} $R9 = 32
    ${OrIf} $R9 = 33
      StrCpy ${RETVAR} 1
    ${ElseIf} $R9 = 5
      StrCpy ${RETVAR} 2
    ${EndIf}
  ${Else}
    System::Call 'kernel32::CloseHandle(p R8)'
  ${EndIf}
!macroend

!macro NSIS_HOOK_PREINSTALL
  !define FreeV6HookID ${__LINE__}

  ${If} ${Silent}
  ${OrIf} $PassiveMode = 1
    ; Unattended: bounded wait, no UI. Proceed either way (stock behavior).
    StrCpy $R6 30
    freev6_wait_${FreeV6HookID}:
      !insertmacro FreeV6ProbeFileWritable "$INSTDIR\${MAINBINARYNAME}.exe" $R5
      !insertmacro FreeV6ProbeFileWritable "$INSTDIR\freev6-helper.exe" $R7
      ${If} $R5 = 0
      ${AndIf} $R7 = 0
        Goto freev6_hook_done_${FreeV6HookID}
      ${EndIf}
      Sleep 500
      IntOp $R6 $R6 - 1
      ${If} $R6 > 0
        Goto freev6_wait_${FreeV6HookID}
      ${EndIf}
      Goto freev6_hook_done_${FreeV6HookID}
  ${EndIf}

  freev6_hook_retry_${FreeV6HookID}:
    !insertmacro FreeV6ProbeFileWritable "$INSTDIR\${MAINBINARYNAME}.exe" $R5
    !insertmacro FreeV6ProbeFileWritable "$INSTDIR\freev6-helper.exe" $R7
    StrCpy $R6 $R5
    ${If} $R7 > $R6
      StrCpy $R6 $R7
    ${EndIf}
    ${If} $R6 = 0
      Goto freev6_hook_done_${FreeV6HookID}
    ${EndIf}
    ${If} $R6 = 2
      ; Nothing is locked — the installer itself cannot write the target
      ; directory (e.g. a machine-wide dir from a non-elevated setup).
      MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "安装程序没有写入安装目录的权限，无法继续安装。$\\n$\\n请右键安装程序，选择“以管理员身份运行”，或换一个你有写入权限的安装目录。" /SD IDCANCEL IDRETRY freev6_hook_retry_${FreeV6HookID} IDCANCEL freev6_hook_cancel_${FreeV6HookID}
      Goto freev6_hook_cancel_${FreeV6HookID}
    ${EndIf}
    ; $R6 = 1: a running image (or a mid-scan antivirus) holds an installed
    ; exe. This is the field-reported case: setup.exe run manually while
    ; FreeV6 is running used to slip past process detection and die with
    ; NSIS's raw "Error opening file for writing".
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "检测到 freev6 仍在运行，无法继续安装。$\\n$\\n请先退出软件：右键任务栏托盘图标 → 退出。$\\n若托盘中没有图标，请先在任务管理器中结束 freev6 进程。$\\n退出后点击“重试”继续安装。" /SD IDCANCEL IDRETRY freev6_hook_retry_${FreeV6HookID} IDCANCEL freev6_hook_cancel_${FreeV6HookID}
    Goto freev6_hook_cancel_${FreeV6HookID}

  freev6_hook_cancel_${FreeV6HookID}:
    Abort "已取消安装：请先退出 freev6 后再运行安装程序。"

  freev6_hook_done_${FreeV6HookID}:
  !undef FreeV6HookID
!macroend

; Runs after a silent in-app update (`/S /FREEV6REL`): relaunch the freshly
; installed build with the elevated token this installer inherited — no UAC
; prompt and no second instance (we deliberately do NOT pass /R, whose
; RunAsUser relaunch would come up unelevated and prompt for consent).
; Interactive installs never carry the flag, so this never fires for them.
!macro NSIS_HOOK_POSTINSTALL
  ${GetOptions} $CMDLINE "/FREEV6REL" $R9
  ${IfNot} ${Errors}
    ${If} ${Silent}
      Exec '"$INSTDIR\${MAINBINARYNAME}.exe"'
    ${EndIf}
  ${EndIf}
!macroend

; ── 用户协议 / 隐私政策 同意勾选页 ─────────────────────────────────────
; The hooks file is included right after MUI2.nsh and BEFORE every MUI page
; declaration, so this `Page custom` becomes the FIRST wizard page (the stock
; script has no License page — !define LICENSE "" skips MUI_PAGE_LICENSE).
;
; Gating: the Next button starts disabled and only enables when the box is
; ticked; the leave function double-checks (defense in depth). Silent installs
; never call page creators (in-app updates unaffected) and /P passive mode is
; skipped via the template's own SkipIfPassive (forward Call is fine — the
; template does the same for its page PRE functions).
Var F6ConsentChecked

!define F6_AGREEMENT_URL "https://github.com/evansrrr/free-v6/blob/main/docs/agreement.md"
!define F6_PRIVACY_URL "https://github.com/evansrrr/free-v6/blob/main/docs/privacy.md"

Page custom F6ConsentCreate F6ConsentLeave

Function F6ConsentCreate
  Call SkipIfPassive
  StrCpy $F6ConsentChecked 0

  !insertmacro MUI_HEADER_TEXT "用户协议与隐私政策" "请阅读以下条款并勾选同意后继续安装"

  nsDialogs::Create 1018
  Pop $R9
  ${IfThen} $(^RTL) = 1 ${|} nsDialogs::SetRTL $(^RTL) ${|}

  ${NSD_CreateLabel} 0 0 100% 62u "本软件为免费、开源的自由软件，采用 MIT 许可证。完整文本将放置在安装目录下，亦发布于项目仓库 https://github.com/evansrrr/free-v6 "
  Pop $R0

  ${NSD_CreateLabel} 0 74u 100% 10u "在浏览器中查看："
  Pop $R0
  ${NSD_CreateLink} 0 90u 70u 12u "用户协议"
  Pop $R1
  ${NSD_OnClick} $R1 F6OpenAgreement
  ${NSD_CreateLink} 84u 90u 70u 12u "隐私政策"
  Pop $R2
  ${NSD_OnClick} $R2 F6OpenPrivacy

  ${NSD_CreateCheckbox} 0 118u 100% 18u "我已阅读并同意《用户协议》与《隐私政策》"
  Pop $R3
  ${NSD_OnClick} $R3 F6ConsentToggle

  ; Next (control id 1) stays disabled until consent is given
  GetDlgItem $R4 $HWNDPARENT 1
  EnableWindow $R4 0
  ${NSD_SetFocus} $R3

  nsDialogs::Show
FunctionEnd

Function F6ConsentToggle
  Pop $R0
  ${NSD_GetState} $R0 $R1
  ${If} $R1 = ${BST_CHECKED}
    StrCpy $F6ConsentChecked 1
  ${Else}
    StrCpy $F6ConsentChecked 0
  ${EndIf}
  GetDlgItem $R2 $HWNDPARENT 1
  EnableWindow $R2 $F6ConsentChecked
FunctionEnd

Function F6ConsentLeave
  ${If} $F6ConsentChecked != "1"
    MessageBox MB_OK|MB_ICONEXCLAMATION "请先勾选同意《用户协议》与《隐私政策》，然后再继续安装。"
    Abort
  ${EndIf}
FunctionEnd

Function F6OpenAgreement
  Pop $R0
  ExecShell "open" "${F6_AGREEMENT_URL}"
FunctionEnd

Function F6OpenPrivacy
  Pop $R0
  ExecShell "open" "${F6_PRIVACY_URL}"
FunctionEnd

; ── 卸载：运行中进程守护 + 勾选“删除应用数据”时连安装目录一起清 ─────
;
; 根因（stock 卸载器）：只 Delete 安装时登记过的文件，最后 RMDir "$INSTDIR"
; 是非递归的 —— 运行期创建的 state\ config\ runtime\ 留在原地 → 目录非空 →
; 安装文件夹也删不掉。而“删除应用数据”勾选（$DeleteAppDataCheckboxState）
; 只处理 $APPDATA\<bundleid> 的 WebView 配置，FreeV6 的数据全在安装目录里。
;
; NSIS_HOOK_PREUNINSTALL 在 Section Uninstall 顶部、stock 的
; CheckIfAppIsRunning 之前展开；POSTUNINSTALL 在勾选处理块之后展开
; （变量声明先于展开点，顺序安全）。
;
; 卸载前必须确保 helper / 桌面进程没有在运行：运行中的 exe 被映射锁住，
; 登记文件的 Delete 会失败，残留照样让文件夹删不掉 —— 与安装钩子同款
; 写入探测 + 重试/取消守护（探测原理见文件头部说明），静默(/S)与被动(/P)
; 模式跳过（无人值守沿用 stock 行为）。

!macro NSIS_HOOK_PREUNINSTALL
  !define FreeV6UnHookID ${__LINE__}

  ${If} ${Silent}
  ${OrIf} $PassiveMode = 1
    Goto freev6_unhook_done_${FreeV6UnHookID}
  ${EndIf}

  freev6_unhook_retry_${FreeV6UnHookID}:
    !insertmacro FreeV6ProbeFileWritable "$INSTDIR\${MAINBINARYNAME}.exe" $R5
    !insertmacro FreeV6ProbeFileWritable "$INSTDIR\freev6-helper.exe" $R7
    StrCpy $R6 $R5
    ${If} $R7 > $R6
      StrCpy $R6 $R7
    ${EndIf}
    ${If} $R6 = 0
      Goto freev6_unhook_done_${FreeV6UnHookID}
    ${EndIf}
    ${If} $R6 = 2
      MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "卸载程序没有删除安装目录内容的权限。$\\n$\\n请右键卸载程序，选择“以管理员身份运行”后重试。" /SD IDCANCEL IDRETRY freev6_unhook_retry_${FreeV6UnHookID} IDCANCEL freev6_unhook_cancel_${FreeV6UnHookID}
      Goto freev6_unhook_cancel_${FreeV6UnHookID}
    ${EndIf}
    MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "检测到 freev6 仍在运行，无法彻底卸载。$\\n$\\n请先退出软件：右键任务栏托盘图标 → 退出（会自动停止免流）。$\\n若托盘没有图标，请在任务管理器中结束 freev6 相关进程。$\\n退出后点击“重试”继续卸载。" /SD IDCANCEL IDRETRY freev6_unhook_retry_${FreeV6UnHookID} IDCANCEL freev6_unhook_cancel_${FreeV6UnHookID}
    Goto freev6_unhook_cancel_${FreeV6UnHookID}

  freev6_unhook_cancel_${FreeV6UnHookID}:
    Abort "已取消卸载：请先退出 freev6 后再运行卸载程序。"

  freev6_unhook_done_${FreeV6UnHookID}:
  !undef FreeV6UnHookID
!macroend

!macro NSIS_HOOK_POSTUNINSTALL
  ; 勾选“删除应用数据” → 递归清空整个安装目录（state/config/runtime 与
  ; 任何残留文件一并删除，文件夹本身随之消失）。
  ; /REBOOTOK：个别被锁文件（如杀软扫描中）改到重启时删除，保证最终目录
  ; 一定清空。未勾选 → 不动：state\config 是用户凭据与设置，必须保留，
  ; 文件夹随数据保留（stock 行为）。
  ${If} $DeleteAppDataCheckboxState = 1
    RMDir /r /REBOOTOK "$INSTDIR"
  ${EndIf}

  ; 系统级残留与「是否删除应用数据」无关，必须无条件清理：
  ;  - `FreeV6 Autostart` 计划任务：不删就会在登录时尝试启动已卸载的 exe，
  ;    任务计划程序里留下一条死任务；
  ;  - %LOCALAPPDATA%\FreeV6 下的更新包是下载缓存（约 8MB），不是用户数据。
  ; 任务本来就可能不存在（用户没开自启），失败一律忽略——清理失败不该让
  ; 卸载流程报错中断。nsExec 不弹控制台窗口，避免卸载时闪一下黑框。
  nsExec::Exec '"$SYSDIR\schtasks.exe" /Delete /TN "FreeV6 Autostart" /F'
  Pop $0
  Delete "$LOCALAPPDATA\FreeV6\freev6-update-setup.exe"
  Delete "$TEMP\freev6-update-setup.exe"
  RMDir "$LOCALAPPDATA\FreeV6"
!macroend
