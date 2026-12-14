# 认证与鉴权规范（auth.md）

## 1. Access Token 与 Refresh Token
- Access Token 有效期：`15m`（15 分钟），使用 RS256 签名。
- Refresh Token 有效期：`14d`（14 天），仅允许在 `/api/v1/auth/refresh` 使用且开启单次轮换（Rotation）。

## 2. 上游认证网关超时与重试策略
- `auth_gateway_timeout`: `30s`（生产默认），压测环境为 `10s`。
- `auth_retry_max_attempts`: `3` 次，仅对 `502`/`503`/`504` 和连接重置触发指数退避（初始 `200ms`，倍率 `2x`）。
- 禁止对 `401` / `403` 进行自动重试，必须直接返回错误并记录审计日志。
