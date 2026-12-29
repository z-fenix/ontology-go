# 备份与恢复

| 目标 | 数值 | 怎么达到 |
| :--- | :--- | :--- |
| 最多丢失多少数据（RPO） | 5 分钟 | 数据库日志最多 1 分钟归档一次，附件每 2 分钟复制一次 |
| 多久恢复服务（RTO） | 4 小时 | 每周一次全量备份、每 6 小时一次增量，恢复时只需重放最近几小时的日志 |

2026-12-19 的实测，都在一台开发机上，备份存储也在本机：

| 场景 | 结果 |
| :--- | :--- |
| 有人持续操作时强杀数据库和对象存储，并清空数据（示例数据） | 丢失最后 45 秒的操作，24 秒后恢复服务 |
| 22 GB 的数据库，最后一次备份后又产生 32 GB 日志 | 10 分 20 秒恢复数据库：还原文件 75 秒，重放日志 545 秒 |

跨机房恢复还受网络带宽限制。附件很多、权限关系达到千万级时的恢复与核对用时没有测过，请用第 5 节的演练测量你自己的环境。

## 1. 备份什么

| 内容 | 方式 |
| :--- | :--- |
| PostgreSQL 里的业务库、OpenFGA 库和 Temporal 库 | [pgBackRest](https://pgbackrest.org) 备份整个实例，可恢复到最近 30 天内的任意时刻 |
| 附件（对象存储） | [rclone](https://rclone.org) 复制到另一个对象存储。源端删除的文件在备份里保留，被替换的移到 `attachments-replaced/` |
| **主密钥** `ONTO_IAM_MASTER_KEY`、`ONTO_SECRETS_MASTER_KEY`，以及备份的加密口令 | **不在备份里，要另外保管**（例如密码管理器或离线保存）。丢了主密钥，登录和已存的密钥都无法恢复；丢了口令，备份无法读取 |
| OpenSearch 索引 | 不备份，恢复后由索引器重建 |
| 本体 YAML | 在你的 Git 仓库里；已发布的版本也在数据库中 |

**三个库要放在同一个 PostgreSQL 实例里**：一起备份，恢复后停在同一时刻，权限和进行中的流程才与业务数据一致。分开放时，分别备份并恢复到同一时刻，再用第 4 节的 `recovery check` 核对。

备份要放在与平台不同的机器或机房，并使用单独的账号。

## 2. 设置

### 数据库

镜像 `deploy/dev/postgres.Dockerfile` 已包含 pgBackRest、[`pgbackrest.conf`](../deploy/backup/pgbackrest.conf) 和脚本 [`postgres-backup`](../deploy/backup/postgres-backup.sh)。需要：

1. PostgreSQL 加上三个参数，修改后重启：

   ```
   archive_mode=on
   archive_timeout=60
   archive_command=pgbackrest --stanza=ontology archive-push %p
   ```

2. 用同一镜像再运行一个容器，命令为 `postgres-backup loop`，用户为 `postgres`，与数据库共用数据目录和套接字目录 `/var/run/postgresql`。它负责定时备份和清理过期备份。
3. 两个容器都设置这些环境变量：

   | 变量 | 说明 |
   | :--- | :--- |
   | `PGBACKREST_REPO1_S3_ENDPOINT`、`_S3_BUCKET`、`_S3_REGION` | 备份存到哪里。不用 TLS 时地址写成 `http://主机:端口` |
   | `PGBACKREST_REPO1_S3_KEY`、`_S3_KEY_SECRET` | 访问密钥 |
   | `PGBACKREST_REPO1_CIPHER_PASS` | 加密口令，第一次备份后不能再改 |
   | `PGBACKREST_PG1_USER` | 能登录本机数据库的超级用户，默认 `postgres` |
   | `BACKUP_INTERVAL`、`BACKUP_FULL_DAYS` | 备份间隔（秒，默认 21600）、全量备份间隔（天，默认 7） |

[`docker-compose.backup.yaml`](../docker-compose.backup.yaml) 是完整的例子，`make backup-up` 可在本机启动。在 Kubernetes 中，把第二个容器放进 PostgreSQL 的 Pod，数据目录和套接字目录用同一个卷：

```yaml
- name: backup
  image: <PostgreSQL 镜像>
  command: ["postgres-backup", "loop"]
  securityContext: { runAsUser: 999 }        # 镜像里的 postgres 用户
  envFrom: [{ secretRef: { name: ontology-backup } }]
  volumeMounts:
    - { name: data, mountPath: /var/lib/postgresql }
    - { name: socket, mountPath: /var/run/postgresql }
```

使用云厂商的托管数据库时，改用它自带的时间点恢复，并确认日志的保存间隔不超过 5 分钟；第 4 节照常适用。

> 不要打开 pgBackRest 的 `archive-async`。在容器里，它的后台进程出错会让 PostgreSQL 重启，备份存储一断开就会发生。

### 附件

Helm 打开 `backup.attachments.enabled`，填好 `backup.attachments.destination`，并在 `secrets.existingSecret` 里加上 `ONTO_BACKUP_S3_ACCESS_KEY` 和 `ONTO_BACKUP_S3_SECRET_KEY`。

## 3. 日常检查

- **数据库**：`postgres-backup status`。日志超过 4 分钟没有归档、或超过 12 小时没有备份时，以非零状态退出，并说明原因。可用作容器的健康检查。
- **附件**：看 CronJob `<release>-ontology-backup-attachments` 最近一次是否成功。
- 归档失败期间，日志会留在数据库磁盘上，直到存储恢复。要给磁盘剩余空间设告警。
- 日志逐段归档，每段 16 MB，实测每段 0.6 到 1 秒。大批量导入时，如果持续产生的日志超过每秒约 16 MB，归档会落后，此时出事丢失的数据可能超过 5 分钟。`status` 会报告落后，导入结束后自动追上。

## 4. 恢复

以下命令以 Docker Compose 为例，`dc` 代表 `docker compose -f docker-compose.dev.yaml -f docker-compose.backup.yaml`。在 Kubernetes 中，把 `dc run … postgres-backup restore` 换成用同一镜像、挂同一个卷的临时 Pod。

**第 1 步：停掉所有平台服务。** 在 Kubernetes 中把各 Deployment 缩到 0。原来的数据库如果还在运行，也要先停掉，不能让两个实例同时写入。

**第 2 步：恢复数据库。**

```
dc stop postgres-backup openfga temporal postgres
dc run --rm --no-deps postgres-backup restore                              # 恢复全部已归档的数据
dc run --rm --no-deps postgres-backup restore "2026-12-19 08:30:00+08"     # 或恢复到某一时刻
dc up -d --no-deps postgres
dc exec postgres postgres-backup wait                                      # 等日志重放完
dc up -d --wait openfga temporal
```

- 误删或误改数据时，选出错之前的时刻；**该时刻之后的所有改动都会丢失**。
- PostgreSQL 启动时报 `recovery ended before configured recovery target was reached`，说明归档里没有这一时刻之后的数据。改用不带时间的恢复。
- 数据库异常退出后，数据目录里可能还有 `postmaster.pid`。确认数据库没有运行后删除它，再恢复。
- 重放日志期间数据库不接受连接。Kubernetes 的存活探针要先关掉或放宽，否则会反复重启。

**第 3 步：恢复附件。** 附件没有丢失时先跳过；第 4 步报告附件缺失时再执行。它只补上缺少的文件，重复执行没有影响。

```
dc up -d rustfs
dc run --rm --no-deps attachments-backup 'rclone copy "backup:$ONTO_BACKUP_S3_BUCKET/attachments" "source:$ONTO_S3_BUCKET" --checksum --fast-list'
```

**第 4 步：核对，并为继续运行做准备。** 用平台镜像里的 `recovery`，环境变量与服务相同，另外加上两个主密钥。每次恢复后，**两条命令都要执行**：

```
recovery check       # 核对，只读。有问题时以状态 1 退出
recovery rebuild     # 补写缺少的权限；删除全部搜索索引，由索引器重建；跳过已丢失变更用过的编号
```

变更编号是发给外部系统的幂等键的一部分。不执行 `rebuild`，恢复后的新变更会沿用丢失变更的编号，外部系统可能把它们当成重复而忽略。

在 Kubernetes 中作为 Job 运行，把 `check` 换成 `rebuild` 即为第二条：

```
helm template <release> <chart> -f <values> --set recovery.enabled=true --set 'recovery.args={check}' \
  -s templates/recovery-job.yaml | kubectl create -f -
```

| `recovery check` 报告 | 怎么办 |
| :--- | :--- |
| 主密钥不对 | 换成原来的主密钥，不要启动服务 |
| 附件缺失或不完整 | 出事前约 2 分钟内上传的附件可能还没复制。让上传人重新上传，其余照常启动 |
| OpenFGA 缺少权限 | 运行 `recovery rebuild`，`fga-sync` 和 `iam-service` 启动后各自补上；对象权限缺得很多时先执行一次 `fga-sync --once` |
| `unrecorded`（不算问题） | OpenFGA 里有、但没有记录的同类权限。可能是手工授予的，也可能来自恢复时刻之后，请逐条确认 |
| `unchecked` | 缺少配置，没有检查这一项。补上环境变量重跑 |

重建搜索索引会为全部对象重新调用向量服务；完成前，全文和语义检索的结果不完整。

**第 5 步：启动服务，恢复备份。** 启动平台服务和 `postgres-backup`，然后立即做一次备份：

```
dc up -d postgres-backup attachments-backup
dc exec postgres-backup postgres-backup run
```

**第 6 步：补做恢复时刻之后的操作。**

- **重新撤销**：恢复时刻之后停用的用户、撤销的令牌和收回的权限会重新生效，要再做一次。
- **核对外部系统**：恢复时刻之后写给外部系统的内容仍在对方那里，平台已不记得；恢复时刻之前未确认的写入会再发一次，幂等键不变。
- **数据源**会自动追上：索引器从恢复时刻的位置继续读取。Kafka 的保留时间要长于恢复所需的时间。

## 5. 演练

每季度至少演练一次。脚本把备份恢复到临时容器里，核对后删除，不影响正在运行的平台：

```
make restore-drill                                # 本机 make backup-up 的备份
make restore-drill TIME="2026-12-19 08:30:00+08"  # 恢复到某一时刻
```

要连权限和主密钥一起核对，先设置 `ONTO_FGA_STORE_ID`（`make backup-up` 把它写在 `.env.fga` 里）、`ONTO_IAM_MASTER_KEY` 和 `ONTO_SECRETS_MASTER_KEY`；没有设置的会列在 `unchecked` 里。

演练其他环境的备份时，在能访问备份存储的机器上设置 `ONTO_BACKUP_*` 等变量，列表见 [`restore-drill.sh`](../deploy/backup/restore-drill.sh) 开头。最后一行是恢复用时，以及如果此刻出事会丢失多久的数据。

`make test-restore` 在本机演练整个平台的损毁与恢复，约 5 分钟，CI 每次都运行。它启动完整平台，先恢复到误删数据之前，再强杀数据库和对象存储并清空它们的数据，然后按本页恢复，核对数据、权限、附件、密钥和外部写回。
