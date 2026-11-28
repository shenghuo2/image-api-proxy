# Docker 版开发指南

部署和使用见 [使用指南](USAGE.md)，Cloudflare 版开发说明见 [Worker 开发指南](https://github.com/shenghuo2/image-api-proxy/blob/feat/cloudflare-workers/docs/DEVELOPMENT.md)。

## 本地运行

需要 Go 1.22+ 和 Node.js 20.19+ 或 22.12+。先构建前端，再启动服务：

```bash
cd frontend
npm ci
npm run build
cd ..
```

```bash
PROXY_ADMIN_KEY='<管理员密钥>' PROXY_NAI_TOKEN='<NovelAI Token>' \
  go run ./cmd/novelai-api-proxy
```

只调试 API 时可以跳过前端构建。Go 服务会自动挂载工作目录下的 `frontend/dist/`；从其他目录启动时，设置 `PROXY_FRONTEND_DIR` 为构建产物目录。显式指定的目录必须含有 `index.html`，否则启动失败。

## 验证

```bash
go test ./...
go test -race ./...
go vet ./...
```

测试使用本地模拟上游，不消耗 NovelAI 点数。前端开发见 [前端文档](../frontend/README.md)。

## Git 提交规范与钩子

本仓库接入了 [`git-conventions`](https://github.com/shenghuo2/git-conventions) 提交规范与本地强校验钩子（配置见 [`.githooks/config.json`](../.githooks/config.json)，细则见 [`AGENTS.md`](../AGENTS.md)）。首次克隆仓库后，在仓库根目录执行一次以下命令以启用本地钩子：

```bash
git config --local core.hooksPath .githooks
```

提交信息需符合 `<type>(<scope>): <中文简述>` 格式；`pre-commit` 会校验暂存路径卫生、防泄密、新增代码英文行内注释、`gofmt`、`go vet` 及前端 `tsc --noEmit`。
