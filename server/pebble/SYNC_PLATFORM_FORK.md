# 同步平台 PocketBase 源码

此目录基于 PocketBase v0.39.11，保留上游许可证。源码通过根目录 go.mod 的本地 replace 参与构建，不从网络下载 PocketBase 包。

本项目修改：core 默认数据库驱动使用 Rust Turso Go；OAuth 提供方只允许 Apple。同步、Schema、中文后台及实时通知位于上级 `../sync/platform`。升级上游时需要重新审查这些修改并执行完整回归。
