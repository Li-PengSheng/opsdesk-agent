# OpsDesk

面向内部服务故障的工单与异步诊断项目。当前阶段提供本地依赖环境和五张核心表的迁移。API、鉴权和 Worker 尚未实现。开发依据见 [v0.1.1 规格](docs/SPEC.md)。

## 本地初始化

需要 Go 1.27.5、Docker Compose 插件、Make 和 OpenSSL。在仓库根目录执行：

```sh
make init
docker compose ps
```

首次执行生成权限为 600 的本地 .env，启动服务并运行 golang-migrate。再次执行保留已有 .env。也可根据 .env.example 手动设置两个随机十六进制密码。Make 会将 .env 作为 shell 配置加载，只使用可信文件。已有数据卷时请保留原密码。

所有端口绑定 127.0.0.1。PostgreSQL 使用 5432，数据库和用户名均为 opsdesk。Redis 使用 6379。RabbitMQ 使用 5672，管理界面位于 http://127.0.0.1:15672，用户名为 opsdesk。

## 开发命令

- `make check` 运行 Go 测试、竞态检测和 vet。
- `make integration` 在独立 schema 中执行建表、检查表数、回滚迁移并验证 schema 为空。需要 PostgreSQL 已启动。
- `make migrate` 应用待执行迁移。
- `make rollback` 回退一个版本。**回退初始版本会删除五张表及其数据。**
- `make down` 停止并移除容器，保留命名卷。用 `make up` 重新启动服务。

## CI 与持续交付

向 main 推送、提交以 main 为目标的 PR 或手动触发 GitHub Actions 时，流水线检查 Go 模块、格式、测试和 vet，在临时环境中启动三个服务，验证迁移重放、回退和重新应用。

main 验证通过后，Actions 保留 Linux amd64 迁移包和 SHA-256 校验文件 14 天。可在对应运行的 Artifacts 中下载，也可在 Linux 上运行 `make package` 本地构建，产物位于 bin/。流水线不自动部署或修改外部数据库。

解压下载的 Actions 文件后，在该目录运行以下命令。迁移工具仅连接本机 5432 端口的 opsdesk 数据库，需预先设置 POSTGRES_PASSWORD。

```sh
sha256sum -c opsdesk-migrate.tar.gz.sha256
tar -xzf opsdesk-migrate.tar.gz
./migrate up
```
