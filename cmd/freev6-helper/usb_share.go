package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yourname/freev6/internal/fsutil"
	"github.com/yourname/freev6/internal/usbshare"
)

// usbAdbTimeout bounds every adb invocation (start-server / devices / reverse
// / intent) so a wedged adb server can never hang proxy start or stop.
const usbAdbTimeout = 8 * time.Second

// Injectable for unit tests; production uses the real adb wrapper.
var (
	usbRunner     usbshare.Runner   = usbshare.Run
	usbResolveADB usbResolveADBFunc = usbshare.ResolveADB
)

type usbResolveADBFunc func(configured string) (string, error)

// usbShareState mirrors the latest USB tunnel outcome so /status can report it
// without spawning adb on every poll.
type usbShareState struct {
	applied bool
	reason  string
	message string
}

func (h *helper) setUSBShareState(state usbShareState) {
	h.usbMu.Lock()
	h.usbState = state
	h.usbMu.Unlock()
}

// usbClaim is one adb reverse mapping this feature created. Claims are
// persisted so ownership survives helper restarts/crashes and failures to
// remove a mapping can be retried by the next stop/shutdown.
type usbClaim struct {
	Serial string `json:"serial"`
	Port   int    `json:"port"`
	// Dest is the PC-side port the mapping pointed at when the claim was
	// recorded. Legacy claims written before this field existed have Dest==0:
	// their destination cannot be verified, so they are dropped without
	// touching any live mapping.
	Dest int `json:"dest,omitempty"`
}

const usbClaimsFilename = "usb-share-claims.json"

func (h *helper) usbClaimsPath() string {
	return filepath.Join(h.root, "state", usbClaimsFilename)
}

// readUSBClaimsLocked reads the owned reverse mappings. Caller holds h.usbMu.
// A missing file means no owned mappings; any other failure is returned so
// callers never silently overwrite or discard ownership records.
func (h *helper) readUSBClaimsLocked() ([]usbClaim, error) {
	raw, err := os.ReadFile(h.usbClaimsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 USB 共享映射记录失败: %w", err)
	}
	var claims []usbClaim
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, fmt.Errorf("USB 共享映射记录损坏: %w", err)
	}
	valid := make([]usbClaim, 0, len(claims))
	for _, c := range claims {
		c.Serial = strings.TrimSpace(c.Serial)
		if c.Serial == "" || (c.Port != usbshare.Port && c.Port != usbshare.ProfilePort) {
			continue
		}
		valid = append(valid, c)
	}
	return valid, nil
}

// writeUSBClaimsLocked persists claims (or removes the file when empty).
// Caller holds h.usbMu.
func (h *helper) writeUSBClaimsLocked(claims []usbClaim) error {
	path := h.usbClaimsPath()
	if len(claims) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("删除 USB 共享映射记录失败: %w", err)
		}
		return nil
	}
	sort.Slice(claims, func(i, j int) bool {
		if claims[i].Serial != claims[j].Serial {
			return claims[i].Serial < claims[j].Serial
		}
		return claims[i].Port < claims[j].Port
	})
	data, err := json.MarshalIndent(claims, "", "  ")
	if err != nil {
		return fmt.Errorf("编码 USB 共享映射记录失败: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("保存 USB 共享映射记录失败: %w", err)
	}
	return nil
}

func (h *helper) usbClaims() ([]usbClaim, error) {
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	return h.readUSBClaimsLocked()
}

// addUSBClaim persists ownership of a mapping about to be created. Callers
// write the claim BEFORE running adb reverse: a helper that crashes between
// the two steps still leaves a record, so the next stop/shutdown can clean
// the mapping up. dest is the PC-side port of the intended mapping.
func (h *helper) addUSBClaim(serial string, port, dest int) error {
	serial = strings.TrimSpace(serial)
	if serial == "" || (port != usbshare.Port && port != usbshare.ProfilePort) || dest <= 0 {
		return fmt.Errorf("无效的 USB 共享映射记录: serial=%q port=%d dest=%d", serial, port, dest)
	}
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	claims, err := h.readUSBClaimsLocked()
	if err != nil {
		return err
	}
	for _, c := range claims {
		if c.Serial == serial && c.Port == port {
			return nil
		}
	}
	return h.writeUSBClaimsLocked(append(claims, usbClaim{Serial: serial, Port: port, Dest: dest}))
}

func (h *helper) removeUSBClaim(serial string, port int) error {
	serial = strings.TrimSpace(serial)
	h.usbMu.Lock()
	defer h.usbMu.Unlock()
	claims, err := h.readUSBClaimsLocked()
	if err != nil {
		return err
	}
	kept := make([]usbClaim, 0, len(claims))
	for _, c := range claims {
		if c.Serial != serial || c.Port != port {
			kept = append(kept, c)
		}
	}
	if len(kept) == len(claims) {
		return nil
	}
	return h.writeUSBClaimsLocked(kept)
}

// usbShareInfo builds the /status payload: stored settings (enabled, link) plus
// the in-memory tunnel state.
func (h *helper) usbShareInfo(stored settings) map[string]any {
	info := map[string]any{
		"enabled": stored.USBShare,
		"port":    usbshare.Port,
	}
	if stored.USBShare && usbshare.ValidUUID(stored.USBShareUUID) {
		info["vlessLink"] = usbshare.Link(stored.USBShareUUID)
	}
	h.usbMu.Lock()
	state := h.usbState
	h.usbMu.Unlock()
	info["applied"] = state.applied
	if !state.applied && state.reason != "" {
		info["reason"] = state.reason
	}
	if state.message != "" {
		info["error"] = state.message
	}
	return info
}

// usbAdbAttempts 是设备检测对瞬时 adb 故障的重试次数：USB 重新枚举 / adb
// server 重启的窗口里，第一次 `adb devices` 会空返回或直接 exit 1（无输出）。
const usbAdbAttempts = 3

// detectUSBDevices 返回已授权的 adb 序列号，对瞬时失败重试：重试前先用
// `adb start-server` 兜底拉起/恢复 adb server（adb 客户端本身也会拉）。
func detectUSBDevices(ctx context.Context, adb string) ([]string, error) {
	var lastErr error
	for attempt := 0; attempt < usbAdbAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
			_, _ = usbRunner(ctx, adb, "start-server")
		}
		devices, err := usbshare.Devices(ctx, adb, usbRunner)
		if err == nil && len(devices) > 0 {
			return devices, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// removeReverseRetry 移除反向端口，失败再试一次（停止时 adb 也可能正抖动）。
func removeReverseRetry(ctx context.Context, adb, serial string, port int) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
		}
		if err = usbshare.RemoveReverse(ctx, adb, usbRunner, serial, port); err == nil {
			return nil
		}
	}
	return err
}

// releaseUsbClaim removes a reverse mapping this feature previously recorded
// for serial+port (left by a crashed helper or an earlier send) before that
// port is created again. Foreign mappings are never touched: they are not in
// the claims file and ReverseTo refuses to overwrite them.
func (h *helper) releaseUsbClaim(ctx context.Context, adb, serial string, port int) {
	claims, err := h.usbClaims()
	if err != nil {
		return
	}
	for _, c := range claims {
		if c.Serial == serial && c.Port == port {
			_, _ = h.removeClaimedMapping(ctx, adb, c)
			return
		}
	}
}

// removeClaimedMapping verifies the live `adb reverse --list` mapping against
// the claim before touching anything. A claim identifies a phone port we once
// mapped, not the live mapping: another tool may have re-used the phone port
// for a different destination, so only a matching destination is removed.
// Results: (true, nil) the mapping was removed and the claim dropped;
// (false, nil) nothing was removed — the mapping is absent (stale claim,
// dropped) or belongs to a different destination (dropped, mapping left
// alone); (false, err) adb/list failed and the claim stays persisted.
func (h *helper) removeClaimedMapping(ctx context.Context, adb string, claim usbClaim) (bool, error) {
	mappings, err := usbshare.ReverseMappings(ctx, adb, usbRunner, claim.Serial)
	if err != nil {
		return false, err
	}
	var live *usbshare.ReverseMapping
	for i := range mappings {
		if mappings[i].PhonePort == claim.Port {
			live = &mappings[i]
			break
		}
	}
	switch {
	case live == nil:
		// Mapping no longer exists (removed externally or never created): the
		// claim is stale, drop it without any adb call.
		_ = h.removeUSBClaim(claim.Serial, claim.Port)
		return false, nil
	case claim.Dest <= 0:
		// Legacy claim without a recorded destination: ownership cannot be
		// confirmed, leave the mapping alone and drop the claim.
		fmt.Fprintf(os.Stderr, "helper: usb share claim tcp:%d on %s has no recorded destination; leaving the mapping untouched\n",
			claim.Port, claim.Serial)
		_ = h.removeUSBClaim(claim.Serial, claim.Port)
		return false, nil
	case !live.DestIsTCP || live.PcPort != claim.Dest:
		// The phone port now forwards somewhere else: not ours anymore.
		fmt.Fprintf(os.Stderr, "helper: usb share claim tcp:%d on %s points to tcp:%d but the live mapping does not match; leaving it alone\n",
			claim.Port, claim.Serial, claim.Dest)
		_ = h.removeUSBClaim(claim.Serial, claim.Port)
		return false, nil
	}
	if removeErr := removeReverseRetry(ctx, adb, claim.Serial, claim.Port); removeErr != nil {
		return false, removeErr
	}
	if claimErr := h.removeUSBClaim(claim.Serial, claim.Port); claimErr != nil {
		fmt.Fprintf(os.Stderr, "helper: usb share claim update after removal failed (will retry): %v\n", claimErr)
	}
	return true, nil
}

// selectUSBDevice picks the single authorized device to operate on. With two
// phones attached adb rejects unqualified reverse/shell commands as ambiguous,
// and guessing one could target the wrong phone, so ask for a single device.
func selectUSBDevice(devices []string) (string, error) {
	if len(devices) == 1 {
		return devices[0], nil
	}
	return "", fmt.Errorf("检测到多台已授权的 USB 设备（%s），请只保留一台手机连接后重试", strings.Join(devices, "、"))
}

// applyUSBShare sets up the USB sharing tunnel after the core is ready:
// resolve adb → require an authorized device → `adb reverse tcp:17891 tcp:17891`.
// Non-blocking by design: any failure is returned in the result map and logged,
// never failing the proxy start.
func (h *helper) applyUSBShare(stored settings) map[string]any {
	if !stored.USBShare {
		h.setUSBShareState(usbShareState{reason: "disabled"})
		return map[string]any{"applied": false, "reason": "disabled"}
	}
	link := ""
	if usbshare.ValidUUID(stored.USBShareUUID) {
		link = usbshare.Link(stored.USBShareUUID)
	}
	fail := func(reason, message string) map[string]any {
		h.setUSBShareState(usbShareState{reason: reason, message: message})
		fmt.Fprintf(os.Stderr, "helper: usb share %s: %s\n", reason, message)
		result := map[string]any{"applied": false, "reason": reason, "error": message}
		if link != "" {
			result["vlessLink"] = link
		}
		return result
	}
	adb, err := usbResolveADB(stored.ADBPath)
	if err != nil {
		return fail("failed", err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
	defer cancel()
	devices, err := detectUSBDevices(ctx, adb)
	if err != nil {
		return fail("failed", "adb 设备检测失败（已重试 3 次）: "+err.Error()+"；可重新插拔 USB 线或在手机上重新允许 USB 调试")
	}
	if len(devices) == 0 {
		return fail("no-device", "未检测到已授权的 USB 调试设备，请检查数据线并确认手机上已允许 USB 调试")
	}
	serial, selectErr := selectUSBDevice(devices)
	if selectErr != nil {
		return fail("failed", selectErr.Error())
	}
	h.releaseUsbClaim(ctx, adb, serial, usbshare.Port)
	// Persist the claim BEFORE creating the mapping: a helper exit between
	// adb reverse and a later claim write would leave a mapping no claim
	// records. RemoveReverse tolerates a mapping that was never created, so
	// cleanup after a failed reverse just drops the pending claim.
	if claimErr := h.addUSBClaim(serial, usbshare.Port, usbshare.Port); claimErr != nil {
		return fail("failed", "保存 USB 共享映射记录失败，隧道未创建: "+claimErr.Error())
	}
	if err := usbshare.Reverse(ctx, adb, usbRunner, serial, usbshare.Port); err != nil {
		if claimErr := h.removeUSBClaim(serial, usbshare.Port); claimErr != nil {
			fmt.Fprintf(os.Stderr, "helper: usb share claim update after failed reverse failed (will retry): %v\n", claimErr)
		}
		return fail("failed", "adb reverse 失败: "+err.Error())
	}
	h.usbMu.Lock()
	h.usbState.applied = true
	h.usbState.reason = ""
	h.usbState.message = ""
	h.usbMu.Unlock()
	fmt.Fprintf(os.Stderr, "helper: usb share tunnel ready: adb reverse tcp:%d -> vless inbound\n", usbshare.Port)
	result := map[string]any{"applied": true, "port": usbshare.Port}
	if link != "" {
		result["vlessLink"] = link
	}
	return result
}

// clearUSBShare removes every reverse mapping this feature owns. Ownership is
// persisted under state/, so mappings left behind by a killed helper are still
// cleaned by the next stop/shutdown; failed removals stay persisted for a retry.
func (h *helper) clearUSBShare() {
	// Owned mappings live in a small state file, so a helper restarted after a
	// crash can still clean them up. Each claim is removed only after adb
	// confirms success; failures stay persisted for the next stop/shutdown.
	claims, claimsErr := h.usbClaims()
	if claimsErr != nil {
		fmt.Fprintf(os.Stderr, "helper: usb share cleanup deferred (claims unreadable): %v\n", claimsErr)
		claims = nil
	}
	if len(claims) > 0 {
		adbPath := ""
		if stored, err := h.loadSettings(); err == nil {
			adbPath = stored.ADBPath
		}
		if adb, resolveErr := usbResolveADB(adbPath); resolveErr == nil {
			// One total deadline (kept bounded even for many claims), but each
			// claim gets its own capped slice: a wedged first claim must not
			// starve the rest, so a removal can use at most half of whatever
			// remains (floored at 3s). Claims left when the budget runs out
			// stay persisted for the next stop/shutdown.
			deadline := time.Now().Add(usbAdbTimeout)
			for _, c := range claims {
				remaining := time.Until(deadline)
				if remaining <= 0 {
					fmt.Fprintf(os.Stderr, "helper: usb share cleanup budget exhausted; %d claim(s) kept for retry\n", len(claims))
					break
				}
				perClaim := remaining / 2
				if perClaim > usbAdbTimeout/2 {
					perClaim = usbAdbTimeout / 2
				}
				if perClaim < 3*time.Second {
					perClaim = 3 * time.Second
				}
				cctx, ccancel := context.WithTimeout(context.Background(), perClaim)
				removed, removeErr := h.removeClaimedMapping(cctx, adb, c)
				ccancel()
				switch {
				case removeErr != nil:
					fmt.Fprintf(os.Stderr, "helper: usb share remove reverse tcp:%d on %s failed (kept for retry): %v\n", c.Port, c.Serial, removeErr)
				case removed:
					fmt.Fprintf(os.Stderr, "helper: usb share reverse tcp:%d removed on %s\n", c.Port, c.Serial)
				default:
					fmt.Fprintf(os.Stderr, "helper: usb share stale claim tcp:%d on %s dropped without removal\n", c.Port, c.Serial)
				}
			}
		} else {
			fmt.Fprintf(os.Stderr, "helper: usb share cleanup deferred (adb unavailable): %v\n", resolveErr)
		}
	}
	// Clear only the displayed tunnel state; pending claims stay on disk and
	// are retried by the next stop/shutdown.
	h.setUSBShareState(usbShareState{})
}

// ensureUSBShareUUID returns the persisted VLESS user UUID, generating and
// saving one on first use. A concurrent writer that stored a UUID first wins.
func (h *helper) ensureUSBShareUUID(existing string) (string, error) {
	if usbshare.ValidUUID(existing) {
		return strings.TrimSpace(existing), nil
	}
	generated, err := usbshare.NewUUID()
	if err != nil {
		return "", err
	}
	if err := h.updateSettings(func(s *settings) error {
		if usbshare.ValidUUID(s.USBShareUUID) {
			s.USBShareUUID = strings.TrimSpace(s.USBShareUUID)
		} else {
			s.USBShareUUID = generated
		}
		return nil
	}); err != nil {
		return "", err
	}
	stored, err := h.loadSettings()
	if err == nil && usbshare.ValidUUID(stored.USBShareUUID) {
		return strings.TrimSpace(stored.USBShareUUID), nil
	}
	return generated, nil
}

// helperAPIPort returns the helper's own API port (the adb reverse target for
// the Clash profile URL the phone fetches). The actual bound port comes from
// the listener chosen at startup — after a bind fallback it differs from
// FREEV6_API_PORT, and mapping the phone to the unavailable reserved port would
// make FlClash fetch a dead endpoint. Only when no listener was recorded
// (tests calling handlers directly) does it fall back to the configured env.
func (h *helper) helperAPIPort() int {
	if h != nil && h.apiPort > 0 {
		return h.apiPort
	}
	_, port, err := net.SplitHostPort(listenAddress())
	if err == nil {
		if value, convErr := strconv.Atoi(port); convErr == nil && value > 0 {
			return value
		}
	}
	return 13335
}

// usbSendRequest is the optional body of POST /api/v1/usb-share/send:
// client selects the phone VPN app ("v2rayng" default, or "flclash").
type usbSendRequest struct {
	Client string `json:"client"`
}

// sendUSBShare pushes the USB share config to the connected phone:
//   - v2rayng: ACTION_SEND text/plain carrying the vless:// link (v2rayNG
//     opens its import dialog);
//   - flclash: adb reverse maps the phone's profile port to the helper API,
//     then a clash://install-config deep link lets FlClash fetch the generated
//     profile (MATCH → VLESS, no CN bypass).
func (h *helper) sendUSBShare(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodPost) {
		return
	}
	// Read and validate the bounded body BEFORE taking the lifecycle lock: a
	// slow sender must not be able to hold h.mu for the server's ReadTimeout.
	// readBodyLimited (MaxBytesReader) rejects oversized bodies outright — a
	// LimitReader would silently accept their prefix and run adb for a
	// request that was never fully validated.
	var input usbSendRequest
	body, ok := readBodyLimited(writer, request, 1<<10)
	if !ok {
		return
	}
	if strings.TrimSpace(string(body)) != "" {
		if err := json.Unmarshal(body, &input); err != nil {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON"})
			return
		}
	}
	client := strings.ToLower(strings.TrimSpace(input.Client))
	if client == "" {
		client = "v2rayng"
	}
	if client != "v2rayng" && client != "flclash" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "不支持的手机客户端: " + input.Client})
		return
	}
	// Serialize with the session lifecycle (start/stop/shutdown hold h.mu):
	// a send racing stopProxy could create the 17892 mapping after
	// clearUSBShare already ran, leaving a stale tunnel behind. Fail fast
	// instead of blocking a start/stop that may take a long time.
	if !h.mu.TryLock() {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "免流正在启动或停止，请稍后再试"})
		return
	}
	defer h.mu.Unlock()
	if shutdownStarted() {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "程序正在退出，请稍后再试"})
		return
	}
	stored, err := h.loadSettings()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "读取设置失败: " + err.Error()})
		return
	}
	if err != nil {
		stored = defaultSettings()
	}
	if !stored.USBShare {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "请先开启 USB 共享"})
		return
	}
	uuid := strings.TrimSpace(stored.USBShareUUID)
	if !usbshare.ValidUUID(uuid) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "USB 共享凭据尚未生成，请先保存设置或启动一次免流"})
		return
	}
	adb, err := usbResolveADB(stored.ADBPath)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), usbAdbTimeout)
	defer cancel()
	devices, err := detectUSBDevices(ctx, adb)
	if err != nil {
		writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "adb 设备检测失败（已重试 3 次）: " + err.Error() + "；可重新插拔 USB 线或在手机上重新允许 USB 调试"})
		return
	}
	if len(devices) == 0 {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "未检测到已授权的 USB 调试设备，请检查数据线并确认手机上已允许 USB 调试"})
		return
	}
	serial, selectErr := selectUSBDevice(devices)
	if selectErr != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": selectErr.Error()})
		return
	}
	switch client {
	case "v2rayng":
		if err := usbshare.SendImport(ctx, adb, usbRunner, serial, usbshare.Link(uuid)); err != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "发送到 v2rayNG 失败: " + err.Error()})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sent": true, "client": client})
	case "flclash":
		h.releaseUsbClaim(ctx, adb, serial, usbshare.ProfilePort)
		profileDest := h.helperAPIPort()
		// Pending claim first: see applyUSBShare for the crash-window reason.
		if claimErr := h.addUSBClaim(serial, usbshare.ProfilePort, profileDest); claimErr != nil {
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "保存 USB 共享映射记录失败，配置端口未创建: " + claimErr.Error()})
			return
		}
		if err := usbshare.ReverseTo(ctx, adb, usbRunner, serial, usbshare.ProfilePort, profileDest); err != nil {
			if claimErr := h.removeUSBClaim(serial, usbshare.ProfilePort); claimErr != nil {
				fmt.Fprintf(os.Stderr, "helper: usb share claim update after failed reverse failed (will retry): %v\n", claimErr)
			}
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": "建立配置订阅端口失败: " + err.Error()})
			return
		}
		profileURL := usbshare.ProfileURL(uuid)
		deepLink := usbshare.ClashDeepLink(profileURL)
		if err := usbshare.OpenDeepLink(ctx, adb, usbRunner, serial, "com.follow.clash", deepLink); err != nil {
			// Rollback on a fresh, bounded context: the request context may be
			// at (or near) its deadline after the launch timeout, and a
			// compensation that reuses it would fail without removing
			// anything while claiming success.
			rbCtx, rbCancel := context.WithTimeout(context.Background(), usbAdbTimeout)
			removed, rbErr := h.removeClaimedMapping(rbCtx, adb, usbClaim{Serial: serial, Port: usbshare.ProfilePort, Dest: profileDest})
			rbCancel()
			message := "发送到 FlClash 失败: " + err.Error()
			if rbErr != nil {
				message += "；撤销配置订阅映射失败，映射可能仍存在（下次停止免流时会重试清理）"
			} else if removed {
				message += "，已撤销配置订阅映射"
			}
			writeJSON(writer, http.StatusBadGateway, map[string]string{"error": message})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sent": true, "client": client, "profileUrl": profileURL})
	}
}

// usbClashProfile serves the FlClash profile for USB sharing. It is the only
// path exempt from the bearer-token check (the phone app cannot send the
// header): the caller must present ?key=<usbShareUuid>, and the profile is
// only served while USB share is enabled.
func (h *helper) usbClashProfile(writer http.ResponseWriter, request *http.Request) {
	if !requireMethod(writer, request, http.MethodGet) {
		return
	}
	stored, err := h.loadSettings()
	uuid := strings.TrimSpace(stored.USBShareUUID)
	if err != nil || !stored.USBShare || !usbshare.ValidUUID(uuid) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "USB 共享未启用"})
		return
	}
	key := strings.TrimSpace(request.URL.Query().Get("key"))
	if subtle.ConstantTimeCompare([]byte(key), []byte(uuid)) != 1 {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "链接无效"})
		return
	}
	writer.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write([]byte(usbshare.ClashProfile(uuid)))
}
