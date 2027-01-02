package mihomo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yourname/freev6/internal/appupdate"
	"github.com/yourname/freev6/internal/mirrors"
)

const (
	// coreManifestRepoSlug 是内核发布仓库；清单随每个 release 一起发布，
	// 与 App 的 version.json 同一套思路（不打 GitHub API，不吃匿名配额）。
	coreManifestRepoSlug = "evansrrr/f6-core"
	// coreManifestCacheName 是清单缓存：拉取失败时回退，避免离线时反复重试。
	coreManifestCacheName = "core-manifest.json"
	coreManifestMaxBytes  = 64 << 10
	coreManifestTTL       = 6 * time.Hour
	coreManifestTimeout   = 6 * time.Second
)

// coreMirrorPrefixes 与 App 更新共用同一批加速线路（单一来源
// internal/mirrors，E5）。var 便于测试注入；生产顺序见 mirrors 包。
var coreMirrorPrefixes = mirrors.Prefixes

// coreManifestFallbackTag 是引导用的固定 tag。
//
// releases/latest/download/core.json 指向"最新正式版"，而预发布版不计入
// latest——在内核还没有任何正式版之前，latest 会 404，首次安装和更新检查
// 都会失效。所以先兜底到一个确定存在的 tag，等 core-v0.2.0 这类正式版
// 发出去之后 latest 自动接管，这段兜底就只剩"多一条候选"的作用。
const coreManifestFallbackTag = "core-v0.2.0"

// CoreAsset 是某个平台上的一份内核发布包。
type CoreAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// CoreManifest 是 f6-core 发布页上的 core.json。
type CoreManifest struct {
	Version   string               `json:"version"`
	Channel   string               `json:"channel"`
	MinApp    string               `json:"minApp"`
	MaxApp    string               `json:"maxApp"`
	Notes     string               `json:"notes"`
	Platforms map[string]CoreAsset `json:"platforms"`

	// FetchedAt 只在缓存里有意义（写入时间），不参与 JSON 往返。
	FetchedAt time.Time `json:"-"`
}

// Asset 返回当前平台对应的发布包。
func (m CoreManifest) Asset() (CoreAsset, bool) {
	asset, ok := m.Platforms[CorePlatformKey()]
	if !ok || strings.TrimSpace(asset.URL) == "" || strings.TrimSpace(asset.SHA256) == "" {
		return CoreAsset{}, false
	}
	if !validCoreAssetURL(asset.URL) {
		return CoreAsset{}, false
	}
	return asset, true
}

// validCoreAssetURL pins a core.json asset URL to https + the GitHub hosts the
// release pipeline publishes to (single source: mirrors.GitHubHosts, E5).
// Anything else (plain http, an arbitrary host,
// loopback) is rejected before it is ever fetched — the SHA is delivered by
// the same manifest, so the URL is the only transport anchor left. A var so
// download-flow tests can point it at a local server.
var validCoreAssetURL = func(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if parsed.Scheme != "https" {
		return false
	}
	for _, host := range mirrors.GitHubHosts {
		if strings.EqualFold(parsed.Hostname(), host) {
			return true
		}
	}
	return false
}

type coreManifestCacheFile struct {
	FetchedAt time.Time    `json:"fetchedAt"`
	Manifest  CoreManifest `json:"manifest"`
}

func coreManifestCachePath(root string) string {
	return filepath.Join(root, "state", coreManifestCacheName)
}

// FetchCoreManifest 取发布清单。有新鲜缓存就直接用；否则逐镜像拉取，
// 全线路失败时回退到过期缓存（离线也能知道"当前有没有更新"这件事发生过），
// 连缓存都没有才报错。
func FetchCoreManifest(root string, force bool) (CoreManifest, error) {
	cached, cachedAt, hasCache := readCoreManifestCache(root)
	if hasCache && !force && time.Since(cachedAt) < coreManifestTTL {
		cached.FetchedAt = cachedAt
		return cached, nil
	}

	manifest, err := downloadCoreManifest()
	if err != nil {
		if hasCache {
			cached.FetchedAt = cachedAt
			return cached, nil
		}
		return CoreManifest{}, err
	}
	manifest.FetchedAt = time.Now().UTC()
	writeCoreManifestCache(root, manifest)
	return manifest, nil
}

func downloadCoreManifest() (CoreManifest, error) {
	// 清单请求与内核包同一条传输约束：重定向链不得离开镜像/GitHub 白名单
	// （A2 签名落地前，这是清单侧唯一可加固的传输防线）。
	client := &http.Client{Timeout: coreManifestTimeout, CheckRedirect: coreRedirectGuard}
	// 清单只有几十 KB，不值得让十几条候选各耗 6 秒：整段限死在 20 秒内，
	// 超时就当"没查到"，交给缓存或 UI 提示。
	//
	// R3-6：候选改为**分波并发**（latest 组 6 条并发 → 全败再兜底 tag 组 6 条
	// 并发，组内按 URL 优先级取最先返回的成功者）。串行时前 2 个镜像黑洞
	// 会把检查拖到 13s；并发后同一批黑洞只会拖 6s（单请求超时内并行等待）。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var lastErr error
	for _, group := range coreManifestURLGroups() {
		manifest, err := fetchManifestGroup(ctx, client, group)
		if err == nil {
			return manifest, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的镜像地址")
	}
	return CoreManifest{}, fmt.Errorf("获取内核清单失败: %w", lastErr)
}

// coreManifestURLGroups 是清单候选的两个优先级组（latest 组 → 兜底 tag 组），
// 组内按 URL 顺序并发拉取。var 便于测试注入。downloadCoreManifest 逐组尝试，
// 组内并发、先到先得（按 URL 优先级取成功者）。
var coreManifestURLGroups = func() [][]string {
	targets := []string{
		fmt.Sprintf("https://github.com/%s/releases/latest/download/core.json", coreManifestRepoSlug),
		fmt.Sprintf("https://github.com/%s/releases/download/%s/core.json", coreManifestRepoSlug, coreManifestFallbackTag),
	}
	groups := make([][]string, 0, len(targets))
	for _, target := range targets {
		urls := make([]string, 0, len(coreMirrorPrefixes)+1)
		for _, prefix := range coreMirrorPrefixes {
			urls = append(urls, prefix+target)
		}
		urls = append(urls, target)
		groups = append(groups, urls)
	}
	return groups
}

// fetchManifestGroup 并发拉取一组候选，返回优先级最高的成功结果（URL 顺序
// 即优先级：镜像在前、直连殿后）。全部失败时返回聚合错误。
func fetchManifestGroup(ctx context.Context, client *http.Client, urls []string) (CoreManifest, error) {
	type result struct {
		index    int
		manifest CoreManifest
		err      error
	}
	results := make([]result, len(urls))
	var wg sync.WaitGroup
	for index, source := range urls {
		if ctx.Err() != nil {
			results[index] = result{index: index, err: ctx.Err()}
			continue
		}
		wg.Add(1)
		go func(index int, source string) {
			defer wg.Done()
			manifest, err := fetchOneManifest(ctx, client, source)
			results[index] = result{index: index, manifest: manifest, err: err}
		}(index, source)
	}
	wg.Wait()
	var failures []string
	for _, r := range results {
		if r.err == nil {
			return r.manifest, nil
		}
		failures = append(failures, r.err.Error())
	}
	return CoreManifest{}, errors.New(strings.Join(failures, "; "))
}

// coreSignatureRequired 决定"清单没有签名"是不是致命错误。
//
// 2026-11-29 起为 true：f6-core 的 core-v0.3.0 已带 core.json.sig，发布链也会
// 给后续每个 release 签名（缺 secret 直接失败）。缺失签名现在按"不可信"拒绝，
// 不留"镜像把 .sig 摘掉就绕过"的降级通道。
//
// 测试用它验证过渡语义，所以保留变量而不是常量。
var coreSignatureRequired = true

// verifyCoreManifest 可注入：测试用它断言"验签被调用、失败即拒绝"，
// 不必为了可测性放宽内置公钥（生产路径仍然只有 appupdate.Verify）。
var verifyCoreManifest = appupdate.Verify

// coreUnsignedNotice 让"清单未签名"每个进程只提醒一次。
var coreUnsignedNotice sync.Once

// verifyCoreManifestResponse 拉同目录的 core.json.sig 并验签。
//
// 内核以管理员权限执行，清单必须和二进制同源可信：镜像能同时改清单和包，
// 只比 sha256 等于没有防线。签名缺失时的处理见 coreSignatureRequired。
func verifyCoreManifestResponse(ctx context.Context, client *http.Client, source string, manifest []byte) error {
	envelope, err := fetchCoreSignature(ctx, client, source+".sig")
	if err != nil {
		if coreSignatureRequired {
			return fmt.Errorf("内核清单缺少签名: %w", err)
		}
		coreUnsignedNotice.Do(func() {
			fmt.Fprintf(ProcessLog, "mihomo: core manifest is unsigned (%v); A2 signature not published yet\n", err)
		})
		return nil
	}
	return verifyCoreManifest(manifest, envelope)
}

func fetchCoreSignature(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "freev6")
	request.Header.Set("Cache-Control", "no-cache")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, 4<<10))
}

// fetchOneManifest 拉取并解析单个清单地址。
func fetchOneManifest(ctx context.Context, client *http.Client, source string) (CoreManifest, error) {
	// Cache-bust：镜像的边缘缓存可能把旧的 latest 钉住。
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return CoreManifest{}, err
	}
	request.Header.Set("User-Agent", "freev6")
	request.Header.Set("Cache-Control", "no-cache")
	response, err := client.Do(request)
	if err != nil {
		return CoreManifest{}, err
	}
	defer response.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(response.Body, coreManifestMaxBytes))
	if readErr != nil {
		return CoreManifest{}, readErr
	}
	if response.StatusCode != http.StatusOK {
		return CoreManifest{}, fmt.Errorf("%s: HTTP %s", hostOf(source), response.Status)
	}
	// 先验签后解析：未签名的字节不能先参与任何解析逻辑。
	if err := verifyCoreManifestResponse(ctx, client, source, data); err != nil {
		return CoreManifest{}, fmt.Errorf("%s: %w", hostOf(source), err)
	}
	manifest, parseErr := parseCoreManifest(data)
	if parseErr != nil {
		return CoreManifest{}, fmt.Errorf("%s: %w", hostOf(source), parseErr)
	}
	return manifest, nil
}

// parseCoreManifest 只做必要校验：版本可解析、有一个带 URL+SHA256 的平台包。
// 其余字段（notes/minApp/channel）留给上层按需使用。
func parseCoreManifest(data []byte) (CoreManifest, error) {
	var manifest CoreManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return CoreManifest{}, fmt.Errorf("invalid core.json: %w", err)
	}
	if !ParseCoreVersion(manifest.Version).Valid() || !coreVersionPattern.MatchString(manifest.Version) {
		return CoreManifest{}, fmt.Errorf("core.json 版本非法: %q", manifest.Version)
	}
	if len(manifest.Platforms) == 0 {
		return CoreManifest{}, fmt.Errorf("core.json 缺少 platforms")
	}
	return manifest, nil
}

// coreVersionPattern pins managed core versions to the exact tag shape the
// release pipeline emits (core-v0.1.0-rc.2, core-v0.3.0-beta.1, core-v0.2.0).
// The version is later interpolated into a file name under cores/, so anything
// outside this shape (e.g. core-v0.1.0-../../../x) is rejected at parse time
// before it can escape the directory.
var coreVersionPattern = regexp.MustCompile(`^core-v\d+\.\d+\.\d+(-[0-9A-Za-z.\-]{1,32})?(\+[0-9A-Za-z.\-]+)?$`)

func readCoreManifestCache(root string) (CoreManifest, time.Time, bool) {
	data, err := os.ReadFile(coreManifestCachePath(root))
	if err != nil {
		return CoreManifest{}, time.Time{}, false
	}
	var cache coreManifestCacheFile
	if err := json.Unmarshal(data, &cache); err != nil {
		return CoreManifest{}, time.Time{}, false
	}
	if !ParseCoreVersion(cache.Manifest.Version).Valid() {
		return CoreManifest{}, time.Time{}, false
	}
	return cache.Manifest, cache.FetchedAt, true
}

func writeCoreManifestCache(root string, manifest CoreManifest) {
	path := coreManifestCachePath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(coreManifestCacheFile{FetchedAt: time.Now().UTC(), Manifest: manifest}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, append(data, '\n'), 0o600)
}

// UpdateCheck 是一次"有没有新内核"的判定结果。
type UpdateCheck struct {
	Installed string
	Latest    string
	Available bool
	Notes     string
	// MinApp / MaxApp 是这版内核兼容的客户端区间：内核可能要求更新的客户端
	// （砍了协议、换了 TUN 栈），也可能只验证到某个客户端版本为止。区间外
	// 一律不提示更新——装上就是"能启动但没网"。
	MinApp     string
	MaxApp     string
	FetchedAt  time.Time
	DownloadMB int64
	// Legacy 表示当前可用内核是老版本遗留的上游 mihomo（尚未换成 f6-core）。
	Legacy bool
	// Suppressed 表示 latest 在本机被 MarkBad（曾启动失败），自动更新已暂停。
	// 与 Available 互斥：UI 用它显式提示"该版本曾启动失败，可强制重试"，
	// 而不是静默吞掉（R3-2：一次环境性失败不该让新内核永久沉默）。
	Suppressed       bool
	SuppressedSince  string
	SuppressedReason string
}

// CheckCoreUpdate 比对本机内核与发布清单。网络问题不算致命：调用方把 Error
// 交给 UI 决定是否提示，不阻塞启动。
func CheckCoreUpdate(root string, force bool) (UpdateCheck, error) {
	store := NewCoreStore(root)
	check := UpdateCheck{}
	if core, err := store.Active(); err == nil {
		check.Installed = core.Version
		check.Legacy = !core.Managed
	}
	manifest, err := FetchCoreManifest(root, force)
	if err != nil {
		return check, err
	}
	check.Latest = manifest.Version
	check.Notes = manifest.Notes
	check.MinApp = manifest.MinApp
	check.MaxApp = manifest.MaxApp
	check.FetchedAt = manifest.FetchedAt
	if asset, ok := manifest.Asset(); ok && asset.Size > 0 {
		check.DownloadMB = asset.Size >> 20
	}
	installed := ParseCoreVersion(check.Installed)
	latest := ParseCoreVersion(manifest.Version)
	isNewer := latest.Valid() && installed.Compare(latest) < 0
	check.Available = isNewer && !store.IsBad(manifest.Version)
	if isNewer && store.IsBad(manifest.Version) {
		check.Suppressed = true
		since, badReason := store.BadInfo(manifest.Version)
		if !since.IsZero() {
			check.SuppressedSince = since.Format(time.RFC3339)
		}
		check.SuppressedReason = badReason
	}
	return check, nil
}

// UpdateResult 是一次更新的产物。
type UpdateResult struct {
	Version  string
	Path     string
	SHA256   string
	Previous string
	// Warning 记录非致命的检查结果（例如 `-t` 配置自检没过，仍然安装）。
	Warning string
	Removed []string
}

// ErrCoreUpToDate 表示清单版本不比本机新（用户主动点"更新"时用 force 绕过）。
var ErrCoreUpToDate = errors.New("已是最新内核")

// verifyCore 是安装前的自检钩子。测试里替换成不做真实进程调用的实现，
// 生产路径永远是 VerifyCore。
var verifyCore = VerifyCore

// minDiskFreeBytes 是磁盘预检的安全余量：发布包（%TEMP% 或 cores 目录内的
// 临时文件） + 解压产物 + 既有索引写放大。低于这个值直接报"磁盘空间不足"，
// 而不是让 io.Copy 半途 ENOSPC 后给用户一句英文系统错误。
const minDiskFreeBytes = 100 << 20

// ensureDiskSpace 预检内核下载/解压所需磁盘空间。assetSize<=0（清单没给）
// 时按典型包大小 50MB 估算。查询失败不阻断（卷不支持等）：后续写失败还有
// ENOSPC 分类兑底。
func ensureDiskSpace(dir string, assetSize int64) error {
	if diskFreeBytes == nil {
		return nil
	}
	need := assetSize
	if need <= 0 {
		need = 50 << 20
	}
	need += minDiskFreeBytes
	free, err := diskFreeBytes(dir)
	if err != nil {
		return nil
	}
	if free < uint64(need) {
		return fmt.Errorf("磁盘空间不足：安装内核约需 %d MB，剩余 %d MB", need>>20, free>>20)
	}
	return nil
}

// diskFreeBytes 是可注入的磁盘剩余空间查询（windows 用 GetDiskFreeSpaceEx；
// 测试里可换假实现）。nil 表示不预检。
var diskFreeBytes func(dir string) (uint64, error)

// isDiskFull 判断一个写错误是否为磁盘满，供 ENOSPC 分类文案使用。
// Windows: ERROR_DISK_FULL(112) / ERROR_HANDLE_DISK_FULL(39)；POSIX: ENOSPC。
func isDiskFull(err error) bool {
	if err == nil {
		return false
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	if runtime.GOOS == "windows" {
		return errno == 112 || errno == 39
	}
	return errno == syscall.ENOSPC
}

// ApplyUpdate 执行完整更新流水线：
//
//	下载 → SHA256 → 解压 → `-v` 自检 → `-t` 配置自检（尽力）→ 切指针 → 删旧
//
// 任何一步失败都不会动现有内核：指针只在自检通过之后才切换，旧版本退为
// previous 保留，等新版本真的跑起来（helper 的健康检查）之后才被 GC。
//
// 需要把"指针切换"与长耗时下载分开互斥的调用方（helper 让 Commit 等在
// startProxy 的启动锁后面，R3-1）请改用 PrepareUpdate + Commit。
func (s *CoreStore) ApplyUpdate(ctx context.Context, manifest CoreManifest, force bool, progress progressSink) (UpdateResult, error) {
	staged, err := s.PrepareUpdate(ctx, manifest, force, progress)
	if err != nil {
		return UpdateResult{}, err
	}
	defer staged.Cancel()
	return staged.Commit()
}

// stagedUpdate 是 PrepareUpdate 的产物：下载/解压/自检全部完成、指针尚未
// 切换。Commit 在调用方的互斥保护内完成指针切换与清理；Cancel 清理临时
// 文件（成功路径也安全：Install 已把 exe rename 走，Remove 只是 no-op）。
type stagedUpdate struct {
	store          *CoreStore
	archivePath    string
	executablePath string
	digest         string
	version        string
	force          bool
	current        Core
	currentErr     error
	warning        string
}

// Cancel 清理本次更新的临时产物。幂等。成功 Commit 也走这里：
// Install 已把 exe rename 走，Remove 只是 no-op；同时必须注销活阶段登记，
// 否则被删除后的路径会一直留在保护集合里。
func (st *stagedUpdate) Cancel() {
	if st == nil {
		return
	}
	if st.archivePath != "" {
		_ = os.Remove(st.archivePath)
	}
	if st.executablePath != "" {
		unmarkLiveStaged(st.executablePath)
		_ = os.Remove(st.executablePath)
	}
}

// Commit 切换指针并清理旧内核。失败时临时文件仍在（可重试），调用方最终
// 负责 Cancel。
func (st *stagedUpdate) Commit() (UpdateResult, error) {
	result := UpdateResult{Version: st.version, SHA256: st.digest, Warning: st.warning}
	// 只有受管内核才有回滚位；老用户的上游内核马上会被删掉，报成 previous
	// 只会让 UI 显示一个已经不存在的版本。
	if st.currentErr == nil && st.current.Managed {
		result.Previous = st.current.Version
	}
	core, err := st.store.Install(st.executablePath, st.version)
	if err != nil {
		if isDiskFull(err) {
			return UpdateResult{}, fmt.Errorf("磁盘空间不足，无法安装内核: %w", err)
		}
		// Windows 上运行中的 exe 被进程映射锁定：rename 覆盖必然失败。给一句
		// 指向行动的中文，而不是让用户看到裸的 Access is denied。
		return UpdateResult{}, fmt.Errorf("安装内核失败（内核文件可能正被运行中的免流或杀毒软件占用，请停止免流后重试）: %w", err)
	}
	result.Path = core.Path
	st.Cancel()
	// 新内核已经落盘并切了指针，此时才轮到清理：
	// 遗留的 58MB 上游内核 + 比 previous 更老的版本。
	result.Removed = append(result.Removed, st.store.DeleteLegacy()...)
	result.Removed = append(result.Removed, st.store.GC()...)
	return result, nil
}

// PrepareUpdate 执行更新的前半段：下载 → SHA256 → 解压 → 自检，不动指针。
// 失败时临时文件已清理；成功后由 Commit 在调用方互斥保护内切指针。
func (s *CoreStore) PrepareUpdate(ctx context.Context, manifest CoreManifest, force bool, progress progressSink) (*stagedUpdate, error) {
	version := manifest.Version
	if !ParseCoreVersion(version).Valid() {
		return nil, fmt.Errorf("清单版本非法: %q", version)
	}
	asset, ok := manifest.Asset()
	if !ok {
		return nil, fmt.Errorf("清单里没有 %s 的内核包", CorePlatformKey())
	}

	current, currentErr := s.Active()
	if !force && currentErr == nil {
		if ParseCoreVersion(version).Compare(current.Parsed()) <= 0 {
			return nil, ErrCoreUpToDate
		}
	}
	if !force && s.IsBad(version) {
		return nil, fmt.Errorf("内核 %s 此前自检失败过，已跳过（可手动强制更新）", version)
	}
	// R3-4：下载/解压动笔前先预检磁盘，别让 io.Copy 半途 ENOSPC。
	if err := ensureDiskSpace(s.CoresDir(), asset.Size); err != nil {
		return nil, err
	}

	urls := coreAssetURLs(asset.URL)
	archivePath, digest, err := downloadAsset(ctx, urls, asset.SHA256, progress)
	if err != nil {
		return nil, err
	}
	staged := &stagedUpdate{store: s, archivePath: archivePath, digest: digest, version: version, force: force, current: current, currentErr: currentErr}

	// 解压 + 自检都放在 cores/ 里做，而不是 %TEMP%：一是免去一次 38MB 的
	// 跨目录拷贝，二是"从临时目录跑起来的可执行文件"本身就是杀软启发式的
	// 高危特征，装在程序自己的目录下能少踩一次误杀。
	if err := os.MkdirAll(s.CoresDir(), 0o700); err != nil {
		staged.Cancel()
		return nil, err
	}
	executable, err := os.CreateTemp(s.CoresDir(), ".incoming-*.exe")
	if err != nil {
		staged.Cancel()
		if isDiskFull(err) {
			return nil, fmt.Errorf("磁盘空间不足，无法暂存内核安装包: %w", err)
		}
		return nil, err
	}
	executablePath := executable.Name()
	_ = executable.Close()
	staged.executablePath = executablePath
	// 登记活阶段：从此刻到 Commit/Cancel 之间，任何 Prune/GC 的 sweep 都不得
	// 因 mtime 超过保留窗口删除它（例如准备完成后长时间等 h.mu/休眠）。
	markLiveStaged(executablePath)
	if err := extractArchive(archivePath, executablePath); err != nil {
		staged.Cancel()
		if isDiskFull(err) {
			return nil, fmt.Errorf("磁盘空间不足，解压内核失败: %w", err)
		}
		return nil, err
	}
	// 自检一：二进制能跑，且自报版本与清单一致（防错包/截断/挂羊头）。
	if err := verifyCore(executablePath, version); err != nil {
		staged.Cancel()
		return nil, err
	}
	// 自检二：用户的真实配置能被新内核接受（尽力而为，不阻断安装——
	// 配置每次启动都会重新渲染，且启动失败还有自动回滚兜底）。
	staged.warning = s.checkConfig(executablePath)
	return staged, nil
}

// coreConfigTestBudget 是配置自检的采纳窗口。
//
// `-t` 要解析整份渲染配置（含 rule-provider、geosite），离线时会被超时拖满。
// 3 秒内跑不完就当"没有结论"，既不阻断也不记警告：更新本身已经有 `-v`
// 自检把关，配置问题还有启动失败回滚兜底。
var coreConfigTestBudget = 3 * time.Second

// checkConfig 用状态目录里现有的渲染配置跑一次 `-t`。没有配置（首次安装）
// 就跳过；3 秒内没跑完同样跳过；跑完但失败只作为警告返回，不阻断更新。
func (s *CoreStore) checkConfig(binaryPath string) string {
	stateDir := filepath.Join(s.root, "state")
	configPath := filepath.Join(stateDir, "mihomo.yaml")
	if !isRegularFile(configPath) {
		return ""
	}
	err := TestConfigWithin(binaryPath, configPath, stateDir, coreConfigTestBudget)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrConfigTestTimeout):
		return ""
	default:
		return fmt.Sprintf("配置自检未通过（仍已安装，启动失败会自动回滚）: %v", err)
	}
}

// coreAssetURLs 给清单里的直连 URL 套上镜像前缀（与 App 更新同一套改写规则）。
// 已经是镜像地址的不重复套。
func coreAssetURLs(rawURL string) []string {
	if !strings.Contains(rawURL, "://github.com/") {
		return []string{rawURL}
	}
	urls := make([]string, 0, len(coreMirrorPrefixes)+1)
	for _, prefix := range coreMirrorPrefixes {
		urls = append(urls, prefix+rawURL)
	}
	return append(urls, rawURL)
}
