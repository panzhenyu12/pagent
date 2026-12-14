# 部署与回滚指南（deploy.md）

## 1. 服务端口与健康检查
- HTTP 服务端口：`8080`
- 健康检查接口：`GET /healthz`（返回 `200 OK`）
- 指标暴露接口：`GET /metrics`（仅内网 `9090` 端口暴露）

## 2. 灰度发布与回滚阈值
- 灰度阶段：先切 `5%` 流量观察 `10m`，再切 `30%`，最后全量。
- 自动回滚触发条件：5xx 错误率 `> 1%` 或 P99 延迟 `> 800ms` 持续 `3m`。
- 紧急回滚命令：`kubectl rollout undo deployment/pagent-api -n prod`
