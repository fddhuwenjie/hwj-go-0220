# 优惠券发行与核销服务

这是一个仅依赖 Go 标准库的内存优惠券服务，提供券批次创建、领取资格、有效期、库存与每用户限领控制、订单批量核销及撤销核销。服务将一个批量核销请求作为单个原子操作：只有请求中的每张券都存在、有效且可用时才会修改状态。

## 业务规则

- 批次有效区间为左闭右开区间 `[valid_from, valid_until)`，起始时刻可以领取和核销，结束时刻已经过期。
- `eligible_users` 为空表示不限制领取用户；非空时只允许名单内用户领取。
- 总库存与每用户限领在同一互斥区内检查并扣减，并发请求不会突破限制。
- 领取、核销和撤销均要求 `request_id`。完全相同的请求可安全重试，重复键携带不同参数会返回冲突。
- 一个订单同时只能有一组有效核销。撤销会原子恢复该订单的全部券，恢复后这些券可用于新订单。
- 服务重启后内存数据会清空，适合本地演示、测试或作为持久化实现的领域核心。

HTTP 路径、请求字段与错误码见 [docs/API.md](docs/API.md)。

## 本地运行

```bash
GOTOOLCHAIN=local go test ./... -count=1
GOTOOLCHAIN=local go test -race ./... -count=1
GOTOOLCHAIN=local go vet ./...
GOTOOLCHAIN=local go build ./...
GOTOOLCHAIN=local go run ./cmd/server
```

服务默认监听 `:8080`，可通过 `HTTP_ADDR` 修改。健康检查为 `GET /healthz`。

## Docker 构建与离线验收

仓库使用固定 Go 1.26.5 多架构基础镜像摘要，模块语言版本为 Go 1.21，并设置 `GOTOOLCHAIN=local`。`build_docker.sh` 复用本机已经预热的基础镜像、模块缓存和编译缓存，不使用 `--no-cache`；缓存缺失时断网构建会直接失败，不会联网补取。

```bash
BUILDER=desktop-linux ./build_docker.sh coupon-service:amd64 linux/amd64
BUILDER=desktop-linux ./build_docker.sh coupon-service:arm64 linux/arm64

docker run --rm --platform linux/amd64 --network none coupon-service:amd64 \
  bash -c 'go version && go env GOOS GOARCH GOTOOLCHAIN && go test ./... -count=1 && go build ./...'

docker run --rm --platform linux/arm64 --network none coupon-service:arm64 \
  bash -c 'go version && go env GOOS GOARCH GOTOOLCHAIN && go test ./... -count=1 && go build ./...'
```

镜像保留 `/workspace` 下的完整源码和 Go 工具链，默认进入 `bash`，不包含 Git 历史、测试轨迹或本机配置。本项目不引用 compose、额外入口脚本或样例环境文件。
