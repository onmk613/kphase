# kphase 文档

| 文档 | 内容 |
|---|---|
| [快速开始](getting-started.md) | 环境要求、构建出包、初始化、加入节点 |
| [cluster.yaml 配置参考](cluster-config.md) | 字段、默认值、校验规则、常见错误 |
| [命令与参数](cli-reference.md) | 所有命令的用法、参数、示例与退出码 |
| [离线物料](offline-artifact.md) | `bundle pack` / `load` / `verify` 的用法 |
| [etcd 备份与恢复](etcd-backup.md) | `etcd snapshot` 三条命令与多成员恢复 |
| [日常运维](operations.md) | 改配置、版本变更、节点下线与重置 |
| [构建、测试与 CI](build-and-ci.md) | Makefile 目标、测试代码组织、发布归档与 GitHub Actions 工作流 |

阅读顺序建议：快速开始 → 配置参考 → 命令参考；需要离线部署时再看离线物料和 etcd 备份。
