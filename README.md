# rags

本地语义检索 CLI。对项目文件建索引，用自然语言搜索（`grep` 的语义版）。

依赖：Qdrant、SiliconFlow API key（[siliconflow.cn](https://siliconflow.cn)）。

## 安装

```bash
git clone git@github.com:chenshao107/rags.git
cd rags
go build -o rags ./cmd/rags/
mkdir -p ~/.local/bin && cp rags ~/.local/bin/
```

## 命令

| 命令 | 说明 |
|------|------|
| `rags init` | 初始化项目（不写向量，需再 `update`） |
| `rags update` | 建索引 / 增量更新 |
| `rags grep <query>` | 语义搜索（`-n` 条数，`-k` 多关键词，`-d` 去重，`-e` explore） |
| `rags files` | 列出已索引文件 |
| `rags config` | 查看配置 |
| `rags projects` | 列出已注册项目 |

`rags --help` 查看各命令详情。

---

## 从命中读原文、分享给同事

`rags grep "升级包下载完后卡住"` 会在命中下方打印可复制的阅读命令。路径相对于知识库根目录，从子目录搜索后也可以原地执行：

```bash
rags show --line 86 -- '研发经验/升级与烧录/FTP 排查.md'
rags grep "升级包下载完后卡住" --json
```

`show` 显示带行号的正文。Markdown 按最近的 ATX 标题（如 `## 校验`）划分，长小节或普通文本最多显示命中附近 41 行。Markdown 文首 YAML 中的 HTTP(S) `source_path`、`source` 优先作为分享链接。要让没有原件链接的文章也能分享，在项目的 `.rags/config.yaml` 中配置文档根网址，例如：

```yaml
docs_base_url: https://docs.example.com/knowledge/
```

`--json` 输出结果数组，含 `score`、`path`、`start_line`、`end_line`、`text`，找到分享链接时附 `share_url`。Agent 先用 `path` 和 `start_line` 调用 `rags show` 阅读本地纯文本，回答时可附分享链接。用户要求核对原件，或本地文本缺少判断所需的图、表或版式信息时，再打开原件核对。普通文本检索兼容旧服务；公共库的结构化结果需要同时更新服务端与查询端。以上显示功能无需重建向量索引。

## 局部更新和自定义同步脚本

`rags update` 默认按项目配置扫描全库。指定一个或多个项目根目录下的现有子目录，可只处理这些目录中的新增、改动、删除和残留向量。父子范围自动合并。指定范围须在配置的 `paths` 内，排除目录、符号链接目录、缺失目录和越界路径会报错。清空一个分类时保留空目录，便于确认删除范围。

```bash
rags update --scope 研发经验
rags update --scope 研发经验/BK7258 --scope 研发经验/通用
```

更新按知识库加独占锁，冲突时后来的任务报错退出。局部更新跳过整库重置和跨项目清理。更新会检查范围内 Qdrant 分块的文件哈希，混有历史版本的文章会重新索引。新分块全部写入后才清理多余的旧分块，每个文件成功后原子替换状态文件。中途失败可以重跑。

### 脚本目录

将本机同步逻辑放到代码仓库和资料库之外，例如 `~/.config/rags/update.d/`。可用 `--hooks-dir` 为一次运行指定目录，或给该库的更新任务设置环境变量 `RAGS_UPDATE_HOOKS_DIR`。只执行指定目录第一层的 `.sh`、`.py`，按文件名顺序运行。可执行脚本使用自己的解释器声明，普通脚本分别使用 `sh` 和 `python3`。

脚本以文档根目录为工作目录，`RAGS_ROOT` 指向该目录。每个脚本把需要更新的相对目录逐行追加到 `RAGS_SCOPE_FILE`。显式 `--scope` 优先于脚本声明。两者都为空时执行默认全库更新。任一脚本以非零状态退出时终止本轮索引，已经复制的文件由脚本自行管理。同步脚本应允许重跑，每次成功都声明目标目录，以便上一次索引失败后重试。

例如将下面的脚本存为 `~/.config/rags/update.d/10-notes.sh`，运行前将 `NOTES_SOURCE` 设为待发布文章目录。示例只复制新增和修改的文件，目标端独有文件会保留。

```sh
#!/bin/sh
set -eu
test -d "${NOTES_SOURCE:?请设置来源目录}"
mkdir -p "$RAGS_ROOT/研发经验"
cp -R "$NOTES_SOURCE/." "$RAGS_ROOT/研发经验/"
printf '%s\n' 研发经验 >> "$RAGS_SCOPE_FILE"
```

本机直接运行 `rags update --hooks-dir ~/.config/rags/update.d`。Docker 部署用仓库内的宿主机入口，支持非交互定时执行。

```bash
./docker/update.sh --hooks-dir ~/.config/rags/update.d
./docker/update.sh --scope 研发经验
```

Docker 入口使用 Bash 和 flock。同步脚本由宿主机当前账号执行，可访问宿主机 Git 仓库和文件目录，随后由容器内的 CLI 写索引。首次使用新参数前要更新 rags 镜像。需要每次运行宿主机脚本时，将定时任务指向此入口。容器启动选项 `RAGS_AUTO_UPDATE` 只在容器内部运行。

## 用法一：个人私有库

适合：自己的项目/文档，本机开发和检索。

**准备 Qdrant：**

```bash
docker run -d --name qdrant -p 6333:6333 -v qdrant_data:/qdrant/storage qdrant/qdrant
```

**初始化（首次会交互配置 API key，写入 `~/.rags/settings.yaml`）：**

```bash
cd ~/my-project
rags init
# 按需编辑 .rags/config.yaml（chunk、overlap 等）和 ~/.rags/settings.yaml（模型）
rags update
```

**日常使用：**

```bash
rags grep "你的问题" -n 10
rags update          # 文档变更后
```

---

## 用法二：公共库（systemd）

适合：编译服务器上共享文档，多人只读检索，维护者用 root 更新。

**一次性（root）：**

```bash
# 配置 /root/.rags/settings.yaml（可先在空目录 sudo rags init 交互生成）
sudo rags init --public --name bk7258-docs /path/to/docs
sudo rags update   # 在 /srv/rags/bk7258-docs 下调参后执行
# 或不指定 name：cd /path/to/docs && sudo rags init --public
```

**检索（任意能进入目录的用户，需本机安装 rags CLI）：**

```bash
cd /srv/rags/bk7258-docs
rags grep "BK7258 OTA 分区"
```

**更新索引（仅 root）：**

```bash
cd /srv/rags/bk7258-docs
sudo rags update
```

---

## 用法三：Docker Compose

适合：不想配 root/systemd，一条 compose 拉起 Qdrant + 公共检索服务。

```bash
cd docker
cp .env.example .env
# 编辑 .env：DOCS_PATH、SILICONFLOW_API_KEY、RAGS_NAME、RAGS_PORT、RAGS_PUBLIC_HOST

docker compose up -d --build
# 按需编辑 DOCS_PATH 下 .rags/config.yaml 和 docker/.env，然后：
./update.sh
```

**检索（宿主机安装 rags CLI，进入文档目录，与私有库用法相同）：**

```bash
cd /path/to/chip/docs          # 对应 .env 里 DOCS_PATH，首次启动后会有 .rags/
rags grep "BK7258 OTA 分区"

cd /path/to/chip/docs/api/     # 子目录内检索，只搜该目录及子树
rags grep "OTA 分区"
```

**更新索引：**

```bash
./update.sh
# 或
docker compose exec rags sh -c 'cd /data/docs && rags update'
```

### SSH 只读访问

需要让远程用户直接检索和阅读知识库时，在 `.env` 中启用 SSH：

```dotenv
COMPOSE_PROFILES=ssh
RAGS_SSH_PORT=39222
RAGS_SSH_PASSWORD=knowledge
```

```bash
docker compose up -d --build
ssh -p 39222 knowledge@服务器地址

cd /path/to/chip/docs
rags grep "BK7258 OTA 分区" -n 5
```

默认用户名和密码均为 `knowledge`。SSH 容器只读挂载文档，并将 `rags`
查询转发给现有检索服务；具体配置见 `docker-compose.yml` 和
`Dockerfile.ssh`。

### Agent Skill 写法

Skill 中写清连接信息、知识库根目录和检索规则即可，例如：

```markdown
---
name: remote-rags
description: 通过 SSH 检索远程只读知识库。
---

# 远程知识库

- 地址：`服务器地址:39222`
- 账号/密码：`knowledge/knowledge`
- 根目录：`/path/to/chip/docs`
- 优先进入相关子目录，再执行 `rags grep "问题" -n 5`
- 可用 `rg`、`find` 和 `less` 精读；禁止执行 `rags update`
- 首次连接可接受指纹；指纹变化时停止并联系维护者确认
```

更具体的命令和行为可按实际知识库补充，部署细节直接查看源码。

---

## License

MIT
