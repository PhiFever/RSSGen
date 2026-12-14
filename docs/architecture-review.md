# 架构评审与待办清单

各项均可独立派发实现，行号会随代码演进漂移，以函数名为准。完成的条目直接从本文删除，历史见 git。

---

## Miniflux 墓碑与历史恢复（2026-12-11）

背景：Miniflux 默认清理任务会物理删除入库超过 60 天的已读条目和超过 180 天的未读条目，删除时往 `entry_tombstones` 写入 `(feed_id, hash)`。生产环境此前一直开着默认清理，已删掉 5027 条，其中 3451 条来自 RSSGen 的 feed。2026-12-11 已在 compose 中设置 `CLEANUP_ARCHIVE_READ_DAYS=-1`、`CLEANUP_ARCHIVE_UNREAD_DAYS=-1` 关闭清理。同一天按屏蔽规则手动删除了 85 号 feed（知乎 canglimo）的 353 条商单并写了墓碑，这批墓碑的 `deleted_at` 都是 `2026-12-11 06:15:22.327554+00`，可以凭这个时间和 feed 认出来。当晚对 RSSGen 的 feed 删掉清理留下的墓碑、重跑回填，找回了大部分条目；85 号随之恢复回来的 142 条商单又按同一组屏蔽规则删除并写了墓碑。现在 RSSGen feed 的墓碑只剩 85 号这 495 条主动删除的。

### 12. 首页置顶动态让 `--stop-after` 在第一条就停 【Worth exploring】

涉及：`internal/route/zhihu/zhihu.go`（`fetchActivitiesPaged` 里按 `stopAfter` 截断的循环）

摩擦：2026-12-11 回填 55、73 号 feed 时带了 `--stop-after`，结果 `scanned=0`，命令照常成功退出，看起来像没有缺失。首页里混着一条 2025-09 的回答，夹在 2026-12 的动态中间，推测是置顶动态，游标早于下界。截断循环碰到第一条早于下界的就认为到底，后面整页新动态连同更早的历史都没扫。不带 `--stop-after` 时首页能正常拿到 8、9 条。这次的绕行办法：先不设下界扫首页，再用首页的 `next_offset` 作 `--start-before`、带下界从第二页扫起。

方向：下界判断只看非置顶动态，或者跳过首页里游标明显乱序的条目；截断导致 `scanned=0` 时至少在汇总里提示。动手前先抓一次首页原始响应，确认置顶动态有没有可识别的字段。

---

## 搁置

### 8. scraper 硬编码知乎专属头上浮为配置 【Speculative】

涉及：`internal/scraper/scraper.go`（chromeHeaderOrder 中的 x-zse-93、x-zse-96）

摩擦：被两条路由共享的底层 scraper 的 header 顺序表里硬写了知乎签名专属头——路由专属细节跨接缝反向泄漏进通用模块，afdian 永远不发这两个头。

搁置理由：现状两条路由都正确工作，header 顺序风控敏感需手动维护，价值在第三条路由或风控排查时才兑现。届时可把 header order 作为 scraper.Config 字段传入或提供合并钩子。
