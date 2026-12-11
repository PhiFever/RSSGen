# 架构评审与待办清单

各项均可独立派发实现，行号会随代码演进漂移，以函数名为准。完成的条目直接从本文删除，历史见 git。

---

## Miniflux 墓碑与历史恢复（2026-12-11）

背景：Miniflux 默认清理任务会物理删除入库超过 60 天的已读条目和超过 180 天的未读条目，删除时往 `entry_tombstones` 写入 `(feed_id, hash)`。生产环境此前一直开着默认清理，已删掉 5027 条，其中 3451 条来自 RSSGen 的 feed。2026-12-11 已在 compose 中设置 `CLEANUP_ARCHIVE_READ_DAYS=-1`、`CLEANUP_ARCHIVE_UNREAD_DAYS=-1` 关闭清理。同一天按屏蔽规则手动删除了 85 号 feed（知乎 canglimo）的 353 条商单并写了墓碑，这批墓碑的 `deleted_at` 都是 `2026-12-11 06:15:22.327554+00`，可以凭这个时间和 feed 认出来。

### 10. 找回被默认清理删掉的 RSSGen 条目 【Worth exploring】

状态：待办。回填已能跳过墓碑条目（统计里的 `tombstoned`）。

摩擦：3451 条 RSSGen 来源的条目已被物理删除，只剩墓碑。数据源（知乎、爱发电）大多还能翻到，但墓碑会挡住重新导入。

方向：先删掉这些 feed 由清理任务留下的墓碑，再对相应 feed 重跑回填。删墓碑时必须排除主动删除留下的那些（比如 85 号 feed 那 353 条商单），否则会被重新导入。还要注意：Entry Import 不走 Miniflux 的屏蔽规则，85 号 feed 里早年被清理掉的商单恢复时会一起回来，需要在回填侧过滤或事后再删一遍。另外，回填导入的状态固定是 `unread`，恢复后会多出大量未读。非 RSSGen 的 1576 条只能指望原站 feed 里还列着，大多找不回来。

验收：恢复后 RSSGen feed 的墓碑只剩主动删除的那些；重跑回填不中止；条目数与恢复前的差额能和墓碑数对上。

---

## 搁置

### 8. scraper 硬编码知乎专属头上浮为配置 【Speculative】

涉及：`internal/scraper/scraper.go`（chromeHeaderOrder 中的 x-zse-93、x-zse-96）

摩擦：被两条路由共享的底层 scraper 的 header 顺序表里硬写了知乎签名专属头——路由专属细节跨接缝反向泄漏进通用模块，afdian 永远不发这两个头。

搁置理由：现状两条路由都正确工作，header 顺序风控敏感需手动维护，价值在第三条路由或风控排查时才兑现。届时可把 header order 作为 scraper.Config 字段传入或提供合并钩子。
