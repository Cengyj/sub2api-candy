# 糖果巡检隔离压测

这些工具只用 Python 标准库和 Docker CLI。每个样本独占一个新建的 Compose 项目。通过正式管理 API 开启策略，普通用户持续调用真实的 `/v1/responses`。只有上游模型由本地程序模拟。压测结束后会删除该项目的容器、临时网络和测试卷。

## 环境与构建

使用 Python 3.9 或更新版本、Docker Compose v2、Linux cgroup v2 和本地 Docker Unix 套接字。macOS 上可在 Docker Desktop 启动后设置 `DOCKER_HOST=unix://$HOME/.docker/run/docker.sock`。Linux 默认使用 `unix:///var/run/docker.sock`。先准备好 `postgres:18-alpine`、`redis:8.4-alpine`、`python:3.13-alpine` 及两份应用镜像。隔离采样过程不会拉取镜像。

下面的命令从仓库根目录运行。基线与待测版本用相同的构建参数和依赖镜像。要复现历史数据，请使用对应的后端提交和样本内记录的镜像 ID，避免浮动标签变化。构建需要预先准备好依赖缓存，或在可下载依赖的构建环境中完成。

```sh
set -eu
umask 077
BASE=4d486b2c99ccd99c70928af8e09946b625fcec5e
CANDIDATE=$(git rev-parse HEAD)
RESULTS=$(mktemp -d)
build_candy_revision() {
    revision=$1
    short=$(git rev-parse --short=12 "$revision")
    git archive --format=tar "$revision" |
        docker build --build-arg VERSION=0.2.30 --build-arg COMMIT="$revision" \
          -t "sub2api-candy-perf:$short" -
}
build_candy_revision "$BASE"
build_candy_revision "$CANDIDATE"
BEFORE=sub2api-candy-perf:$(git rev-parse --short=12 "$BASE")
AFTER=sub2api-candy-perf:$(git rev-parse --short=12 "$CANDIDATE")
cd tools/candybench
python3 -B -m unittest discover
```

上面的 `RESULTS` 是全新目录。也可以直接指定本机已构建、提交号匹配的镜像。识别 `sub2api-candy-monitor:<12位提交号>` 和 `sub2api-candy-perf:<12位提交号>` 两类本地标签。禁止传入真实站点、数据库、账号或凭据。

## 单组比较

下面每组使用相同的参数。一次只运行一个样本，避免同时编译。更换前后次序再重复能帮助识别宿主机噪声。不要覆盖已有样本。

```sh
measure_candy_pair() {
    label=$1
    shift
    python3 -B run.py --out "$RESULTS/$label-old" --image "$BEFORE" "$@"
    python3 -B run.py --out "$RESULTS/$label-new" --image "$AFTER" "$@"
    python3 -B compare.py "$RESULTS/$label-old" "$RESULTS/$label-new" > "$RESULTS/$label.csv"
}
measure_candy_pair same --accounts 16 --cycles 6 --interval 10
measure_candy_pair default --accounts 216 --cycles 3 --interval 120
measure_candy_pair off --off --accounts 16 --cycles 6 --interval 10
```

可用以下参数复现各类压力和保护场景。长测按实际秒数运行，不会加速数据库时间。

```sh
for targets in 12 18 20 24 28 30 32 34; do
    measure_candy_pair "ten-$targets" --accounts "$targets" --cycles 6 --interval 10
done
measure_candy_pair one --interval 1 --cycles 60 --accounts 2 --explicit --question fixed
measure_candy_pair contention --interval 2 --cycles 30 --accounts 1 --slots 2 --explicit --question fixed
measure_candy_pair pause --interval 5 --cycles 5 --accounts 1 --explicit --question fixed --action pause
measure_candy_pair move --interval 5 --cycles 7 --accounts 1 --action move --passes 3 \
    --script correct,incorrect,correct,correct,correct,correct,correct
measure_candy_pair faults --interval 5 --cycles 8 --accounts 1 --explicit --question fixed \
    --action pause --script correct,rate_limited,server_error,ungradable,correct,incorrect,correct,correct
measure_candy_pair timeout --interval 120 --cycles 1 --accounts 1 --action pause --script timeout
measure_candy_pair limit --interval 4 --cycles 7 --accounts 2 --question fixed \
    --check-ms 170 --script-account 1 --script limit_requests
```

### 上游受限的对照样本

上面的 `limit` 让账号 1 每次都收到请求数耗尽的 HTTP 429，预计 14 秒重置，建议 5 秒后重试。账号 2 每轮答对。持续巡检应在第 0、16 秒向账号 1 发起请求，账号 2 仍每 4 秒一次。对照旧行为可将 `BEFORE` 设为 `sub2api-candy-perf:4afaa9fff9d6`。检查 `faults`、上游回执和每个账号的原始到期时间。受限和等待中的周期都不计入有效结果，等待期间没有合成记录，审计仍将这些时段列为 `absent`。这个样本预期无法全覆盖。

| 模拟模式 | 可核对的信号 |
| --- | --- |
| `limit_requests`、`limit_tokens` | 请求或 Token 剩余量为零，带对应重置头 |
| `limit_credit`、`limit_quota` | 明确的余额不足或一般额度不足，没有可靠的重置时间 |
| `limit_window` | 用量受限和两个 Codex 时间窗。隔离站使用 API Key，只认通用用量错误。OAuth 分窗判定使用 Go 测试中的模拟传输验证 |
| `limit_sse`、`limit_json` | HTTP 200 内的用量或项目支出错误 |
| `limit_unknown`、`rate_limited` | 只有建议重试时间，或没有可识别的原因。都按原计划检查 |

- 默认使用标准模式、动态组、随机题、单轮、`gpt-6.1-sol`、中等思考强度，站点并发 2，单账号并发 4，普通业务每秒 8 个请求。可用 `--mode shared` 或 `--mode isolated` 测试简单模式。移组仅适用于标准模式下的来源组。
- `--check-ms 550` 与 `--biz-ms 120` 控制模型延迟。故障脚本中的 `timeout` 会模拟 100 秒耗时，使用至少 120 秒的周期观察真实超时。脚本默认按全局收包次序循环。多账号时用 `--script-account 16` 把故障脚本固定到第 16 个账号的收包顺序，其余账号一直答对。
- 每格应用和 PostgreSQL 各 1 核、512 MiB，Redis 0.25 核、128 MiB，模拟上游 0.5 核、192 MiB。采样前核对镜像、配额、网络和端口。应用只有随机回环入口，上游仅在内部网络可达。不会复用当前站点或本地真实用户。
- 普通业务按单调钟固定到达，以 JSON、SSE 交替发送，延迟从计划发起时刻算起，包含本机发起延迟。业务账号与巡检共享路由，动作场景另有一个备用账号且保留独立的业务组绑定。误发、响应格式错误、断流和账本不一致都会单独暴露。
- 业务预热 5 秒，普通组有 3 秒尾窗，动作组有 16 秒尾窗。业务主指标覆盖整段计划时长，首尾请求也要核对返回、账单与扣款。启站延迟、预检、策略保存和 SQL 采样时长单列。
- 可选 `--capture-only` 将原始记录与离线复核分开。只有命令成功退出、无容器重启和 OOM 的样本才可使用。每次使用当前脚本从原始文件重算，不应直接合并不同版本的摘要。

## 离线复核

```sh
python3 -B audit.py "$RESULTS/same-old" "$RESULTS/same-new"
python3 -B compare.py "$RESULTS/same-old" "$RESULTS/same-new"
```

`observations.json.gz` 含模拟请求的脱敏回执、题目、证据、SQL 统计、容器计数器、普通业务时序和账本。用 `audit.py --save` 仅在摘要缺失时生成 `summary.json`。用 `compare.py` 依次传入旧版和新版目录，可传多对。脚本核对频率、调用与 Token 上限、账号与负载、资源限额、模拟程序及数据库镜像、采集脚本和业务请求数。CSV 的 `same_calls_and_reported_tokens` 单独指出实际调用和上报 Token 是否也相同。

| 指标 | 计算方法 |
| --- | --- |
| 计划时段 | 启用后数据库最早的原始到期时间作为锚点。账号数乘周期数，每个账号每个时段都必须恰有一条记录。停止巡检的对照组分母为 0。 |
| 可复核 | 上游独立回执与账号、原始问题、请求区间唯一匹配，复算答案并核对调用、结算、终态、报告与时间。答对和答错均有效。 |
| 按时 | 可复核且运行事务在下一次原定到期之前提交。最后一轮结束前 20 毫秒请求紧停，提前取消或未完成仍算缺口。 |
| 稳定覆盖 | 逐账号核对每一个时段。仅当所有账号全周期按时、账目闭合、无错误派发及普通请求失败时，才把本次样本判为全覆盖。 |
| 每分钟 | 按时结果数乘 60 除以计划总秒数。迟到只记入可复核数。不能用调用量、任务完成数或平均速率代替每个账号的覆盖。 |
| 用量 | 每个计划时段最多一次模拟上游调用，预留 160 输入和 107 输出 Token。单独报告请求数、按请求预留量、报告实际记录量。技术错误若无用量回执，不代表真实模型免费。 |
| 动作 | 用同一处置 ID、运行 ID 和有序证据链复查。以 PostgreSQL 事务提交时刻计算发现、处置、恢复。缓存确认另计。仅在独立动作样本库写入观察触发器。 |
| 资源 | 用主窗口内各容器约每秒一次的 cgroup v2 首末采样差计算 CPU 核数和 I/O，覆盖时长见 `duration_s`。工作集按内存减非活跃文件页计算。总峰值为各容器峰值之和，可高于实际同时峰值。汇总仅计应用、PostgreSQL 和 Redis。模拟上游独列。 |
| SQL | `pg_stat_statements` 在策略启用前清零，紧停后读取，涵盖启停。规划和执行时间可含等待，不能直接当作 CPU。 |

`clean` 检查采样与账目、故障分类、业务和并发约束。`full_coverage` 还要求每个计划时段按时、没有漏调、未完成动作或取消。故障注入样本可以审计通过而未全覆盖。检查 `missed`、`unsettled`、`uncertain`、`calls_without_match`、`faults` 和 `actions.incomplete` 确定具体原因。单副本模拟结果不构成生产环境承诺。
