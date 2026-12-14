# 架构评审与待办清单

各项均可独立派发实现，行号会随代码演进漂移，以函数名为准。完成的条目直接从本文删除，历史见 git。

---

## 搁置

### 8. scraper 硬编码知乎专属头上浮为配置 【Speculative】

涉及：`internal/scraper/scraper.go`（chromeHeaderOrder 中的 x-zse-93、x-zse-96）

摩擦：被两条路由共享的底层 scraper 的 header 顺序表里硬写了知乎签名专属头——路由专属细节跨接缝反向泄漏进通用模块，afdian 永远不发这两个头。

搁置理由：现状两条路由都正确工作，header 顺序风控敏感需手动维护，价值在第三条路由或风控排查时才兑现。届时可把 header order 作为 scraper.Config 字段传入或提供合并钩子。
