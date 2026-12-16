# 业务扩展接入

完整的 [云方法开发手册](../docs/云方法开发手册.md) 包含 `ctx` 参考、跨表批量操作、VS Code 试跑与 AI 编写方法。

## 在后台添加云方法

在开发环境的「数据库」创建普通业务集合，例如 `tasks`，设置必填文本 `title` 与布尔字段 `done`。Pebble 自动管理 `_created_by`。如果创建只允许通过云方法，可使用下面的 Create Rule：

```text
@request.auth.id != '' && @request.context = 'cloud' && _created_by = @request.auth.id
```

要查询列表，给集合设置 List Rule，例如 `_created_by = @request.auth.id`。关联集合需要 View Rule。用 `returning` 读取写入后的记录也需要 View Rule。

在「云方法」点击「新建云方法」，输入 `tasks.create`。在「入参配置」添加 `title`，选择文本，勾选必填，最大长度填 120。在「数据权限」添加 `tasks`，勾选「新增」和「查询」。保存以下脚本：

```js
function handle(input, ctx) {
    const title = input.title.trim();
    if (!title) throw ctx.error("INVALID_TITLE", "请输入标题");
    const { rows } = ctx.db.from("tasks")
        .insert({ title, done: false })
        .returning(["id"])
        .execute();
    return rows[0];
}
```

在「试跑」选一个开发环境测试用户，在标题输入框里填「买牛奶」，点击「运行并回滚」。要看真实同步效果，可以选择提交到开发库，并为 `tasks` 发布同步规则。保存草稿后发布到开发，再从版本页将同一个版本发布到生产。生产环境需要先部署集合及 API 规则。停用或切换版本影响后续执行，已提交的记录保存在原环境。

选中方法后，点击详情顶部的「删除云方法」并确认。此操作只作用于当前环境，会下线生效版本、取消待执行的注册任务，并永久移除草稿、版本和执行记录。脚本已提交的业务数据会保留。

App 使用登录会话调用。为每次新业务操作生成唯一的 `requestId`，同一次操作重试时复用原 ID 和参数。

```swift
let task = try await pebble.functions.invoke(
    "tasks.create",
    input: .object([
        "requestId": .string(requestId),
        "title": .string("买牛奶")
    ])
)
```

## JavaScript 数据库 API

- `select()` 或 `select("*")` 查询全部可读字段，`select(["id", "title"])` 查询指定字段。支持 `eq`、`neq`、`in`、`notIn`、`is`、`gt`、`gte`、`lt`、`lte` 和 `containsText`。使用 `where(f => f.or(f.and(...), f.and(...)))` 表达嵌套组合，链上的筛选按 AND 合并。
- `expand("project.workspace")` 直接展开关联对象，`expand("task_checks_via_task", { as: "checks" })` 读取反向明细。省略 `fields` 时使用目标集合在当前版本获准的全部可读字段。给路径上的每张表勾选「查询」。主表使用 List Rule，关联目标使用 View Rule。
- 多次调用 `order()` 可以设置主次排序，`limit(n)` 指定页大小。下一页用相同查询加 `cursor(nextCursor)`。结果为 `{rows, nextCursor?}`。默认按 ID 排序，每页默认 50 条，最多 100 条。
- `single()` 要求恰好返回一条，`maybeSingle()` 允许零条，结果为 `{row}`。用 `count().where(...).execute()` 统计符合条件的可见记录，得到 `{count}`。
- `insert(objectOrArray)` 支持批量新增。 `update(patch).in("id", ids)` 批量应用同一补丁，`updateMany([{id, patch}])` 为每条指定不同值。
- `delete().in("id", ids)` 和 `delete().eq("id", id)` 执行严格的按 ID 删除。缺失、越权或仍需处理关联的记录会使整次调用回滚。脚本可先显式删除明细再删主记录。
- 写入返回 `{affected}`。集合开通「查询」且记录通过 View Rule 后，新增和修改可用 `returning(["id"])` 获取 `rows`。批量新增的返回顺序与输入一致。后台按表授权查询、新增、修改和删除。保存草稿时自动记录可读、可写字段，新增字段需重新保存并发布后才对新版本开放。集合 API 规则以实际用户身份执行。
- `ctx.user` 提供 `id`、`environment`。用 `ctx.log(...values)` 输出试跑日志，用 `throw ctx.error("CODE", "消息")` 返回业务错误。方法同步返回 JSON 值。所有查询链以 `.execute()` 执行。

每次调用最多执行 40 次数据库操作、读取 500 条记录、写入 100 条记录。写入授权启用后，App 调用需要 `requestId`。跨表的业务写入和收据共用一个事务，试跑默认回滚。Worker 有 3 秒执行预算，单服务最多并发 4 个 JS Worker。脚本由受信任的管理员发布。

## 用户注册后自动触发

将触发方式选为「用户注册成功」。脚本从 `ctx.user.id` 读取新用户 ID，从 `ctx.event` 读取 `id`、`type` 和 `occurredAt`。系统会在正式账号注册事务中为已发布的对应版本写入执行任务，提交后再运行脚本。可以先选择开发环境的正式账号，点击「模拟注册并回滚」。

事件任务按方法独立执行。短暂失败最多尝试 4 次（含首次执行），写入和成功状态在同一事务内提交。停用方法会取消尚未执行的事件。后台「执行记录」显示最近 100 条执行记录，可查看失败原因、脚本行号和重试状态。已结束的记录保留 30 天。

## Go 生命周期扩展

应用也可通过 `modules.Platform.On(event, handler)` 注册生命周期处理器，再把注册表传给 `platform.Options.Extensions`。前置处理参与主事务，返回错误会拒绝操作。后置事件写入持久 outbox，处理器需要可幂等重试。
