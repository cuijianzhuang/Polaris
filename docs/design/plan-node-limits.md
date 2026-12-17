# 设计：套餐内节点流量上限（套餐模板层下发节点配额）

状态：已实现（2026-12-17，批 1 后端 PR #687、批 2 前端随其后）

## 1. 背景

套餐（`store.Group`，`plan = true`）现在只能定义**账号级**总流量（`TrafficLimit`）、有效期、重置策略、设备/IP 数、节点倍率（`PlanNodeRate`）等。运营里有一类常见诉求：套餐总流量不变，但**贵线路节点要单独限量**——例如套餐 100 GB 总量，其中 IEPL 专线节点最多用 20 GB，其余节点不限。

这个能力在**用户维度其实已经存在**：管理员可以在用户抽屉里逐个用户、逐个节点手填上限（`UserNodeQuota.Limit`）。缺的只有**套餐模板层**：套餐上没法定义「本套餐用户在某节点的上限」，`applyPlan` 也不会下发，所以每个用户都要管理员手工填一遍，套餐改版时还要逐个改。

一句话方案：**不新建第二套配额体系**——套餐侧只加一张「套餐 × 节点 → 上限」的定义表，套餐生效（`applyPlan`）与套餐保存时把定义**物化**进已有的 `UserNodeQuota`，计量、触顶摘除、周期重置、订阅页展示全部沿用现有链路。

## 2. 现状（已核实，含代码位置）

- **用户×节点配额模型已有**：`store.UserNodeQuota`（`internal/store/models.go:1510`），主键（UserID, NodeID），字段 `Extra`（节点流量包总量）/ `ExtraUsed`（流量包已耗）/ `Limit`（本周期该节点上限，0 = 不限）/ `Used`（本周期该节点已用，**按节点倍率换算后**的字节）。`Capped()` = `Limit > 0 && Used >= Limit`；`PackLeft()` = 流量包剩余。
- **结算已有**：`chargeNodeQuota`（`internal/panel/nodequota.go:43`）在流量结算时按节点记账——`Used` 先累加全部流量，流量包优先抵扣、抵扣部分不计账号额度；`flipped` 标记触顶/流量包耗尽的状态翻转。
- **触顶摘除已有**：`nodeQuotaUsers`（`nodequota.go:103`）给出某节点上被上限摘除的用户集与靠流量包续命的用户集，节点规格构建 `internal/panel/spec.go:205` 据此把被摘用户排除出该节点的下发名单——**只停这一个节点**，不影响其他节点与账号本身。
- **周期重置已有**：`applyPlan` 在新周期（reset）时清零该用户全部 `UserNodeQuota.Used`（`internal/panel/plans.go` 的 reset 分支）；另有 `resetNodeUsage`（`nodequota.go:66`）与用户操作里的批量清零（`internal/panel/userops.go`、`api_users.go`）。流量包是一次性的，重置不清 `Extra/ExtraUsed`。
- **管理员手工入口已有**：`GET/PUT/DELETE /users/:id/node-quotas[/:node]`（`nodequota.go:147/164/219`），写操作已有审计 `user.node_quota` / `user.node_quota_delete`。前端在用户抽屉 `web/src/pages/users/UserDrawer.tsx` 的 `NodeQuotas` 组件（:429），可编辑流量包与节点上限、可清零本期、可移除。
- **用户侧展示已有**：订阅信息页经 `nodeQuotaLines`（`nodequota.go:118`）渲染「本期 已用 / 上限」与「流量包剩余」，触顶行标红。物化后自动生效，不用改。
- **套餐侧的先例**：`store.PlanNodeRate`（`models.go:1787`）就是「套餐 × 节点」副表——主键（PlanID, NodeID）+ 值；`Group.NodeRates` 是 `gorm:"-"` 的请求期字段，由 `plansNodeRates`（`internal/panel/list_batch.go:66`）批量填充；保存时在 `savePlan`（`plans.go:270`）里整组替换（删光重建、只存非零值），且变更受许可证 `FeaturePlanAddons` 门控。套餐编辑器在 `web/src/components/Plans.tsx`，「套餐专属节点倍率」一节按套餐可用节点（reach）逐行渲染输入框。本设计的新表与新字段**完全照这个先例走**。
- **归属标记的先例**：中转与游戏权益早有「套餐拥有整组权益」的口径——`User.FwdSource` / `User.GameSource`（`models.go:310/332`，取值 `""` / `"plan"` / `"grant"`），`applyPlan` 整组覆盖，并对被覆盖的直授权益写审计 `forward.grant_overwritten_by_plan` / `game.grant_overwritten_by_plan`（见 `docs/design/user-relay-quota.md` D2）。本设计的 `source` 标记是同一模式在节点配额上的复刻。
- **缺口（本设计要补的全部）**：①套餐上没有节点上限定义；②`applyPlan` 不物化节点上限；③`UserNodeQuota` 没有来源标记，套餐同步无法区分「自己下发的」和「管理员手填的」，整组覆盖会误伤手工条目。

## 3. 数据模型

### 3.1 新表 `PlanNodeLimit`（套餐节点上限定义）

照 `PlanNodeRate` 的形状（`internal/store/models.go`，加入 AutoMigrate 清单，紧挨 `PlanNodeRate` 注册）：

```go
// PlanNodeLimit is a plan's per-node traffic cap for its users,
// materialised into UserNodeQuota.Limit when the plan applies.
type PlanNodeLimit struct {
    PlanID string `gorm:"primaryKey;size:32"`
    NodeID string `gorm:"primaryKey;size:32;index"`
    Limit  int64  `gorm:"not null"` // bytes per period, counted after the node multiplier
}
```

- 只存 `Limit > 0` 的行；**没有行 = 该节点不限**（只受套餐总流量约束）。与 `NodeRates`「只存非零倍率」同一约定，表里不出现 0 值行。
- `Group` 加请求期字段（与 `NodeRates` 并列）：

```go
// NodeLimits caps each plan user's traffic on a node per period
// (professional edition), filled per request.
NodeLimits map[string]int64 `gorm:"-" json:"nodeLimits,omitempty"`
```

由 `plansNodeLimits`（新，仿 `plansNodeRates`，`internal/panel/list_batch.go`）批量填充；`planView` / `listPlans` 一并带出。

### 3.2 `UserNodeQuota` 加来源标记

纯增量加一列（HA 同步升级约束：只加列、不改既有列类型与语义）：

```go
// Source says who owns Limit: "" / "manual" = an admin set it in the
// user drawer, "plan" = materialised from the user's plan.
Source string `gorm:"size:8" json:"source"`
```

- 取值：`""` 与 `"manual"` 同义（管理员手工，含全部存量行——存量行默认 `""`，天然归为手工，**零数据迁移**）；`"plan"` = 套餐下发。
- `Source` 只描述 `Limit` 的归属。`Extra/ExtraUsed`（流量包）永远是管理员手工资产，套餐同步**从不触碰**（见 §4.3）。
- 不加 `SourcePlanID`：清理旧套餐下发条目发生在 `applyPlan` 事务内，按 `Source = "plan"` 整组处理即可定位，不需要知道是哪一个套餐发的（审计明细里写套餐名足够）。

### 3.3 校验

- `planReq` 加 `NodeLimits map[string]int64`（字节）。保存时：负数拒绝（400，与倍率校验同风格报错）；只接受**套餐可用节点集合（reach）之内**的节点，集合外的条目丢弃不存（与编辑器只渲染 reach 节点一致，避免存进永不生效的死配置）；`Limit = 0` 的条目按「不限」处理、不落行。
- 上限单位与 `UserNodeQuota.Limit` 一致：**倍率换算后**的字节（和抽屉手填、订阅页展示同口径），编辑器以 GB 输入、提交时换算。

## 4. 生效链路

### 4.1 套餐保存（定义层）

`savePlan`（`internal/panel/plans.go:270`）在现有 `NodeRates` 整组替换的同位置处理 `NodeLimits`：

1. 请求带 `NodeLimits`（非 nil）时，在同一事务里删光该套餐的 `PlanNodeLimit` 旧行、按 §3.3 过滤后重建非零行。
2. 变更门控与倍率一致：新旧不一致时要求许可证 `FeaturePlanAddons`（节点倍率已挂在这个开关下，节点上限是同一节的姊妹字段，不新造收费维度）。
3. 定义变了 → 触发 §4.2 的存量同步；没变 → 什么都不做（保存其他字段不惊动用户配额）。

### 4.2 存量同步（套餐改上限 → 已开通用户整组覆盖）

口径（用户已拍板）：**套餐修改节点上限后，该套餐的存量用户立即按整组覆盖同步**——与节点可达范围、限速「修改后立即生效」的既有行为一致（套餐编辑器注脚现文案即如此声明这两类）；流量总量与到期仍是下次开通/续费才更新，不在本设计内改变。

同步动作（新函数 `syncPlanNodeLimits(tx, plan)`，由 `savePlan` 在定义变化时调用）：

- 遍历 `plan_id = 套餐` 的全部用户，逐个执行 §4.3 的物化对账（目标定义 = 套餐最新 `PlanNodeLimit` 全集）。
- 只动 `Source = "plan"` 的条目与尚不存在的条目；`Source` 为手工的条目**逐条跳过**，其 `Limit` 原样保留（哪怕与套餐定义不同）。
- 同步完成后对**受影响节点**逐个 `MarkDirty`，让触顶状态变化（新触顶 / 解除触顶）在下一次规格构建时立即生效，不等自然流量结算。
- 审计：整次同步写**一条**汇总审计 `plan.node_limits_synced`（操作者、套餐名、受影响用户数、逐节点的新旧上限摘要），不逐用户刷屏；单个用户的条目变化仍可在其抽屉里看到结果。同步失败按用户粒度记录并继续（单个用户失败不回滚整批），失败数写入汇总审计明细。

### 4.3 物化对账（applyPlan 与存量同步共用）

新内部函数 `materializeNodeLimits(tx, u, p)`，语义是「让该用户 `Source = "plan"` 的上限集合恰好等于套餐 p 的定义集」：

1. 读套餐定义集 `D = {nodeID: limit}`（`PlanNodeLimit` 全行）与该用户现有全部 `UserNodeQuota` 行。
2. 对 `D` 中每个节点：
   - 无现有行 → 新建行（`Limit = D[node]`、`Source = "plan"`，其余字段零值）。
   - 现有行 `Source = "plan"` → `Limit` 更新为 `D[node]`（不变则不动）。
   - 现有行手工来源 → **跳过**（手工优先，套餐不覆盖）。
3. 对现有 `Source = "plan"` 但节点**不在** `D` 中的行：把 `Limit` 清 0、`Source` 清回 `""`——条目自此不再受套餐管辖；**行本身不删**（行上可能挂着流量包 `Extra`，删行会把管理员给的流量包一起毁掉）。行若同时 `Extra = 0`，留着也只是一行全零记录，`nodeQuotaLines` 与抽屉都会按「未设置」呈现，可由管理员随手移除，不做自动删行。
4. 全程不碰 `Extra`、`ExtraUsed`、`Used`。`Used` 的清零只走现有路径（§4.4）。

`applyPlan`（`plans.go:68`）在现有事务内、写完用户字段与套餐成员关系之后调用一次 `materializeNodeLimits(tx, u, p)`。所有 `applyPlan` 入口自动覆盖：商店购买（`shop.go`）、兑换/邮件码（`mailcode.go`）、管理员指派/切换套餐（`api_users.go` 的 `setUserPlan` 与批量）、到期降级到兜底套餐（`plans.go` 的 fallback 路径同走 `applyPlan`）。换套餐时旧套餐的下发条目先被第 3 步清掉、新套餐定义随即写入，天然完成「旧的清理、新的生效」。

### 4.4 与周期重置的关系

- `applyPlan` 的 reset 分支现在清零该用户**全部**行的 `Used`（不分来源）——**保持不变**：周期是账号级的，手工条目与套餐条目同周期清零，与现状一致（现状抽屉手填上限也是这样被清的）。
- 周期自动重置（`resetNodeUsage` 等既有路径）同理不变。
- 续费同套餐（renew 且账号 active）不 reset：`Used` 保留，物化只更新 `Limit` 本身——上限调高后若 `Used < 新上限`，触顶自动解除（`Capped()` 是实时判定，无状态位要清）。

## 5. 界面

### 5.1 套餐编辑页（`web/src/components/Plans.tsx`）

- `Edit` 结构加 `nodeLimits: Record<string, string>`（GB 字符串，与 `nodeRates` 同模式）；`blank` / 回填 / 提交换算仿 `nodeRates` 三处。
- 在「套餐专属节点倍率」一节**紧下方**新增一节「套餐节点流量上限」（同一个 `ProTag` 门控、同一 `reach` 节点集逐行渲染）：每行 = 节点名 + GB 输入框，占位文案「不限」，行尾 hint 说明「本套餐用户每个流量周期在该节点最多用多少，超出只停该节点；按节点倍率换算」。
- 编辑器底部注脚文案补充一句：节点上限修改后**立即同步已开通用户**（只覆盖套餐下发的条目，管理员给单个用户手工设的上限保留）。
- `web/src/types.ts` 的套餐类型加 `nodeLimits?: Record<string, number>`；新增文案按惯例补 en 词典并跑 i18n-check。

### 5.2 用户抽屉（`web/src/pages/users/UserDrawer.tsx` 的 `NodeQuotas`）

接口先行：`nodeQuotaView`（`nodequota.go:141`）随模型自动带出 `source` 字段，前端 `NodeQuota` 类型加 `source`。

每行按来源分两种呈现：

- **手工条目**（`source` 为空/`"manual"`）：现状不变——可编辑上限、可清零本期、可移除。
- **套餐下发条目**（`source = "plan"`）：节点名旁加一枚「套餐」标注（小 chip，文案「套餐下发」）；**上限值置灰只读**，旁注「由套餐「{套餐名}」下发，在套餐编辑里修改」（套餐名取该用户当前套餐）。仍可操作的部分：
  - **流量包**：照常可加/可改（流量包是手工资产，与上限来源无关）；
  - **清零本期**：照常可用；
  - **编辑上限**按钮换成「改为手工」：点击后把当前值带入既有编辑表单，保存即经 `putNodeQuota` 写 `Source = "manual"`（见 §5.3），行首标注随之消失、脱离套餐同步——表单上方加一行警告文案「保存后该条转为手工设置，套餐再改上限不会同步到这条」；
  - **移除**：对套餐下发行语义是「清掉这条的套餐上限」（`Limit` 清 0、来源清空，行与流量包保留），按钮文案与确认提示写明「下次套餐同步或续费时会重新下发」。
- 区块顶部 hint 补一句来源说明：「带『套餐』标注的上限由用户所在套餐下发；手工设置的不受套餐同步影响。」

### 5.3 管理员 API 的来源写入规则（`putNodeQuota`）

- 请求带 `limit` 字段（即管理员显式设上限，含设 0）→ 该行 `Source` 置 `"manual"`。这是「手工接管」的唯一入口，与 §5.2 的「改为手工」是同一动作。
- 只改流量包（`extra` / `addExtra`）或只 `resetUsed` → `Source` 不动（给套餐下发行加流量包不会把行抢成手工）。
- `deleteNodeQuota` 不变（整行删除）；套餐下发行被整行删掉后，下次同步/生效会按定义重新物化——属预期行为，抽屉移除按钮的文案已按 §5.2 区分处理，整行删除只保留给手工行。

### 5.4 用户侧（订阅页 / 用户中心）

不改：物化后的上限就是普通的 `UserNodeQuota.Limit`，订阅信息页「本期 已用 / 上限」与触顶标红（`nodeQuotaLines`）自动呈现。不标注来源（用户不需要知道上限是套餐定的还是管理员定的，数值与效果无区别）。

## 6. 边界（逐条定死）

1. **上限调低到已用量以下**：物化/同步后 `Used >= Limit` 即 `Capped()` 为真——不追溯、不扣量，下一次规格构建（同步已 `MarkDirty` 受影响节点）就把该用户从该节点摘除；已建立的连接不主动踢（与现有触顶行为一致）。上限调高或清零后自动恢复下发，同样靠实时判定，无需人工干预。
2. **生效顺序（节点上限 vs 套餐总流量）**：两个额度独立判定、**谁先到谁停**，全部是现有机制：节点上限到顶只摘该节点（账号在其他节点照常）；账号总流量到顶账号转 limited、全节点停（流量包例外见第 3 条）。不存在谁覆盖谁。
3. **节点上限与节点流量包的关系**：沿用现状——`Used` 累计该节点的**全部**流量（含流量包抵扣的部分），到顶即摘，**流量包不能绕过节点上限**（`nodeAccess` 里 capped 优先于 pack）。流量包的特权只对账号总流量生效（账号触顶后仍可凭包在未触节点上限的节点上用）。
4. **游戏加速流量**：`#game` 影子身份走独立账本（`game_used`），不计入 `UserNodeQuota.Used`，节点上限对游戏流量**不生效**——与现状一致，本设计不改变。
5. **节点移出套餐可用范围**：保存套餐时该节点已不在 reach，其 `PlanNodeLimit` 行按 §3.3 在整组替换时自然消失；存量同步随即按 §4.3 第 3 步清掉各用户对应的套餐下发上限（流量包与行保留）。管理员对该节点的手工条目不受影响（手工配额本就不依赖套餐 reach，现状 `putNodeQuota` 也不校验）。
6. **节点被删除**：删节点现有逻辑已连带删该节点的全部 `UserNodeQuota`（`internal/panel/api_nodes.go` 删节点事务）；新表 `PlanNodeLimit` 在同一事务里按 `node_id` 一并删除，不留孤儿定义。
7. **套餐被删除**：删套餐现有逻辑已连带删 `PlanNodeRate`（`internal/panel/api_users.go` 的删组路径）；`PlanNodeLimit` 同样处理。该套餐用户名下的套餐下发条目在其换套餐/重新开通时由 §4.3 清理；套餐删除本身不批量动用户行（与删套餐的现有语义一致，用户 `PlanID` 的收尾走既有路径）。
8. **用户换套餐 / 套餐到期降级**：都走 `applyPlan`，物化对账自动完成旧清新立（§4.3）。用户被移出一切套餐（`setUserPlan` 传空）时：现有实现保留用户当前限额不回收——节点配额对齐这一语义，套餐下发条目**保留现状不自动清**（管理员可在抽屉逐条改手工或移除）；此点与「换套餐必清旧」不矛盾：有新套餐接管才对账。
9. **手工与套餐同节点相遇**：同一（用户，节点）只有一行，`Limit` 只有一个值、一个来源。先后关系只有两种结局：先手工后套餐——套餐跳过（手工赢）；先套餐后手工（抽屉改上限）——来源翻转为手工（手工赢）。**任何路径下手工都优先**，且翻转必经管理员显式动作并记审计（`user.node_quota` 现有审计带上来源变化）。
10. **上限为套餐独有、用户不在任何套餐**：`PlanNodeLimit` 只是定义，不产生任何用户行；无套餐用户永远不受套餐节点上限影响。
11. **倍率变化的交互**：`Used` 是倍率换算后字节；节点倍率或套餐倍率（`PlanNodeRate`）事后修改**不回溯**已累计的 `Used`（现状如此），上限的实际宽严随之浮动——属既有口径，文档与编辑器 hint 不额外承诺。
12. **同步规模**：存量同步是 O(套餐用户数 × 定义节点数) 的行级 upsert，在保存套餐的请求内同步执行；套餐用户量级（千级以内）可接受，不引入异步任务。若日后单套餐用户破万，再议分批——本期不做。

## 7. 审计

- 套餐定义变更：`savePlan` 现有审计之外，节点上限部分随 §4.2 的 `plan.node_limits_synced` 汇总审计留痕（无存量用户时记 `plan.node_limits_changed`，只记定义变化）。
- 套餐生效物化：并入 `applyPlan` 既有返回明细——明细串在现有「套餐 X 开通/续费…」后追加「节点上限：{节点名} {上限}、…」（仅列非空定义），不新增审计动作名。
- 手工接管（来源 plan → manual）：复用 `user.node_quota` 审计，明细注明「由套餐下发改为手工」。
- 汇总审计的 Detail 含逐节点新旧值，便于事后对账；不含用户级流水（用户级结果看抽屉与订阅页）。

## 8. 测试要点

后端（`internal/panel`，SQLite + PG 双跑既有 CI）：

- 物化对账：无行新建 / 套餐行更新 / 手工行跳过 / 定义删除后清 Limit 保行保包，四态各一例。
- `applyPlan` 集成：新购套餐后目标节点行出现且 `Source = "plan"`；换套餐后旧定义清除、新定义生效；续费不 reset 时 `Used` 保留、只换 `Limit`；reset 时 `Used` 清零且 `Limit` 为新值。
- 存量同步：改套餐上限后存量用户整组更新、手工条目逐条不变；同步后新触顶用户经规格构建被摘除（走 `nodeQuotaUsers` / spec 断言）；汇总审计恰好一条。
- 保存校验：负数 400；reach 外节点被丢弃；`Limit = 0` 不落行；无许可证时改上限被 `FeaturePlanAddons` 拦、只改其他字段不拦。
- API 来源规则：`putNodeQuota` 带 limit → 来源翻手工；只加流量包 → 来源不动；套餐下发行整行删除后再次同步被重新物化。
- 回归：`chargeNodeQuota` / 触顶 / 流量包既有测试全绿（本设计不应触碰结算逻辑）。

前端：

- 套餐编辑器回填/提交 `nodeLimits` 与 `nodeRates` 互不串扰；i18n-check 0 missing。
- 抽屉活测截图：套餐下发行（标注 + 上限置灰 + 「改为手工」）、手工行（现状）、同一用户两类行并存。

## 9. 分批实施建议

- **批 1（后端）**：`PlanNodeLimit` 表 + `UserNodeQuota.Source` 列（AutoMigrate 纯增量）、`plansNodeLimits` 填充与 `planReq`/`savePlan` 整组替换 + 门控、`materializeNodeLimits` 接入 `applyPlan`、`syncPlanNodeLimits` 存量同步 + 审计、`putNodeQuota` 来源规则、删节点/删套餐的连带清理。后端测试全覆盖 §8。
- **批 2（前端）**：套餐编辑器节点上限一节、抽屉来源呈现与「改为手工」、types 与 en 词典。
- **文档同步**（随批 1/2 落地，按既定规矩）：`docs/user-guide.md` 套餐章节补「节点流量上限」小节（定义、同步口径、手工优先）、用户管理章节补抽屉来源标注说明；本文档状态改「已实现」。

两批各自独立可合；批 1 合并后套餐上限已可通过 API 定义并生效，只是编辑器未上。

## 10. 待定问题

无。口径已由用户于 2026-12-17 全部拍板：套餐加节点上限表（不填 = 不限）、`applyPlan` 物化下发、加 `source` 区分套餐下发与手工直授（套餐只覆盖自己下发的、手工保留）、套餐改上限后存量用户整组覆盖同步并记审计。本文与既有先例（`PlanNodeRate` 的表形状与门控、中转/游戏权益的来源与覆盖审计）冲突之处，以本文为准的部分仅限节点配额这一处，不外溢。
