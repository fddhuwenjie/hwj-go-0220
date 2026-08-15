# HTTP JSON 接口

所有响应均为 JSON，时间字段使用 RFC 3339 格式。标识符不能为空、不能含空白或斜杠，长度不得超过 128 个字符。请求体最大为 1 MiB，未知字段、多个 JSON 值和格式错误都会返回 `400 invalid_input`。

## 健康检查

`GET /healthz` 返回 `200` 与 `{"status":"ok"}`。

## 创建批次

`POST /v1/batches`

```json
{
  "id": "spring-2032",
  "name": "春季满减券",
  "valid_from": "2032-03-01T00:00:00Z",
  "valid_until": "2032-04-01T00:00:00Z",
  "total_stock": 1000,
  "per_user_limit": 2,
  "eligible_users": ["user-1", "user-2"]
}
```

`eligible_users` 可以省略或传空数组。批次标识已存在时返回 `409 idempotency_conflict`。

## 查询批次

`GET /v1/batches/{batch_id}` 返回批次配置与当前 `claimed` 数量。

## 领取券

`POST /v1/batches/{batch_id}/claims`

```json
{"user_id":"user-1","request_id":"claim-request-001"}
```

成功返回券码、批次、用户、状态和领取时间。未开始、已过期、无资格、库存耗尽及达到用户限额会分别返回 `not_started`、`expired`、`ineligible`、`out_of_stock` 和 `user_limit`。

## 批量核销

`POST /v1/redemptions`

```json
{
  "order_id": "order-1001",
  "request_id": "redeem-request-001",
  "coupon_codes": ["A1B2C3D4", "E5F6A7B8"]
}
```

每次最多提交 100 张券，重复券码无效。服务先验证整组券，再一次性写入核销状态；任一券不存在、过期或不可用时，整组都不改变。相同券集合即使顺序不同，也视为同一个幂等请求。

## 撤销核销

`POST /v1/redemptions/{order_id}/cancel`

```json
{"request_id":"cancel-request-001"}
```

成功后该订单的所有券恢复为 `available`，并清除订单号和核销时间。相同请求可重试，订单不存在返回 `404 not_found`。

## 查询券

`GET /v1/coupons/{coupon_code}` 返回当前券状态。

## 错误格式

```json
{"code":"invalid_input","message":"invalid input"}
```

常见 HTTP 状态为 `400` 输入错误、`403` 无领取资格、`404` 资源不存在及 `409` 状态或幂等冲突。
