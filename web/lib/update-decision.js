/*
 * App-update decision (R4-2 阶段二): the pure core of checkForUpdate, split
 * out of app.js so CI can test it without a DOM or a helper.
 *
 * 输入是 /update/latest 的响应、客户端自报版本与通道标志；输出是"要不要
 * 提示更新"及其全部展示信息（版本/直链/哈希/说明/Release 页）。规则：
 *   * 正式版构建永不采纳预发布候选（即使 latest 指向了 beta）；
 *   * beta 构建在正式通道之外多看一份 res.beta，取两候选中更高者；
 *   * 远端不比本机新 → 不提示；版本形状不对 → 不提示；
 *   * sha256 不是 64 位十六进制 → 不带哈希（下载端会拒绝无哈希清单）。
 */
(function (root, factory) {
  const api = factory(root);
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.FreeV6UpdateDecision = api;
})(typeof globalThis !== 'undefined' ? globalThis : this, function (root) {
  'use strict';

  const versionLib = (root && root.FreeV6Version) || require('./version.js');

  function decide({ payload, currentVersion, preview, ownerRepo }) {
    if (!payload || !payload.update) return null;
    const current = String(currentVersion || '');
    const candidates = [];
    if (payload.version) candidates.push({ version: String(payload.version).trim(), source: payload });
    if (preview && payload.beta && payload.beta.version) {
      candidates.push({ version: String(payload.beta.version).trim(), source: payload.beta });
    }
    // 正式版构建永不采纳预发布：即使某天 latest 指到了 beta 也不升级。
    const usable = candidates.filter((item) => preview || !/-/.test(item.version));
    const best = usable.reduce((acc, item) => (
      !acc || versionLib.cmpVersion(item.version, acc.version) > 0 ? item : acc
    ), null);
    const remote = best ? best.version : '';
    if (!best || !/^\d+\.\d+\.\d+/.test(remote) || !current || versionLib.cmpVersion(remote, current) <= 0) {
      return null;
    }
    const repo = ownerRepo || 'evansrrr/free-v6';
    return {
      version: remote,
      url: best.source.download,
      sha: /^[0-9a-f]{64}$/i.test(best.source.sha256 || '') ? best.source.sha256 : '',
      notes: best.source.notes || '',
      htmlUrl: `https://github.com/${repo}/releases/tag/${encodeURIComponent(best.source.tag || `v${remote}`)}`,
    };
  }

  return { decide };
});
