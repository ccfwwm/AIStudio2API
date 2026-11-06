# 异步图片、视频与 R2

此版本只修改 AIStudio2API。sub2api 使用本目录中的两个协议模板，源地址填写
`https://aistudio.aicodeme.xyz`，账号认证填 AIStudio2API 的 API Key。
媒体适配器拒绝私网 HTTP，不能在模板中使用 Docker 内网地址。

## 配置

在服务器 `/opt/aistudio2api/data/.env` 设置以下变量。凭据不进入 GitHub 仓库。

```dotenv
R2_ENDPOINT=https://ACCOUNT.r2.cloudflarestorage.com
R2_BUCKET=webimage
R2_REGION=auto
R2_ACCESS_KEY_ID=YOUR_S3_ACCESS_KEY
R2_SECRET_ACCESS_KEY=YOUR_S3_SECRET_KEY
R2_PUBLIC_BASE_URL=https://cdnimage.aicodeme.cn
MEDIA_TASK_WORKERS=1
MEDIA_RETENTION_DAYS=15
```

任务库为 `runtime/media-tasks.db`，暂存目录为 `runtime/media-task-spool`。
与已有三个 SQLite 数据库独立。没有配置 R2 时，旧接口继续工作，新增异步图片接口返回 503。
R2 配置变更需要重启服务。管理页保存常规设置会保留这些配置，页面不返回 R2 凭据。

## 图片

`POST /v1/images/tasks` 接受 `model,prompt,images,resolution,aspect_ratio,response_format,n`。
`n` 只能为 1，`response_format` 支持 `url,b64_json,both`，默认 URL。

```json
{
  "model": "gemini-3.1-flash-image",
  "prompt": "一只坐在窗边的橘猫",
  "resolution": "1K",
  "aspect_ratio": "1:1",
  "response_format": "url",
  "n": 1
}
```

也可提交 Gemini 原生 body 至
`/v1beta/models/{model}:generateContent?async=true&delivery_compat=true`。
该模式将 `responseModalities` 的 IMAGE、TEXT、两者分别解释为 Base64、URL、两者。
不启用 `delivery_compat` 时保留原生模态语义。

所有新任务返回 202；使用 `GET /v1/images/tasks/{id}` 查询。
查询始终返回轻量的 URL 元数据；`/{id}/result` 才返回所选的完整图片格式。
`/{id}/content` 是鉴权下载接口。

## 视频

`POST /v1/videos` 支持 JSON 或 multipart；JSON 推荐使用
`model,prompt,duration,resolution,aspect_ratio,images,audios,videos,task`。
`seconds` 接受整数及整数字符串；同时存在时 `duration` 优先。
`GET /v1/videos/{id}` 返回 `url,output,expires_at`，`/{id}/content` 支持鉴权与 Range 下载。
Gemini `predictLongRunning` 同样接入此队列，操作名称、查询格式保持 Gemini 形式；首版一次一个结果。

素材接受公开 HTTP(S) URL、完整 Data URL，或 `{url}` / `{b64_json,mime_type}`。
图片角色支持普通参考及单独的 `first_frame`；`last_frame`、音频参考、视频编辑和续写
未验证前明确拒绝。不会忽略或近似转换不支持的参数。

## 幂等与恢复

提交时发送 `Idempotency-Key`。同一 API Key 下相同请求返回同一任务，内容冲突返回 409。
`GET /v1/media/tasks/by-idempotency/{key}` 是只读恢复接口。原始 API Key 不落任务库。

重启后排队任务继续执行；已落盘的生成结果仅重试上传。没有结果检查点的在途生成标记
`unknown`，需要核实上游状态，不能盲目重新生成。

任务仅在 R2 上传及 CDN 可读性检查成功后变为 `completed`。
Base64 是返回格式，所有成功媒体仍统一存储到 R2。
到期后结果接口返回 410，清理每小时执行，仅删除登记在本服务任务中的对象。
R2 对象使用 `Cache-Control: no-store`，避免当前 CDN 的浏览器缓存最低 TTL 延长已删除结果的可访问时间。

## sub2api

导入并发布两个模板，只绑定目标图片／视频模型；不要覆盖其他供应商绑定。
模板只从 `output[]` 解析结果，CDN 下载不携带账号 API Key，默认每 5 秒轮询。
入参使用 sub2api 的统一 `prompt,images` 等字段；原生 Gemini body 直接调用 AIStudio2API。
sub2api 对外仍返回自身任务和附件链接，原始 CDN URL 可在 AIStudio2API 查询及结果页取得。
保留现有定价；没有有效价格时保持模型绑定禁用。

## GitHub 发布

`Media Build and Deploy` 先运行项目 checks，再构建 linux/amd64 镜像。
PR 只检查及构建；main 推送成功后发布 GHCR 的 SHA 标签并自动部署。
工作流需要 `PROD_SSH_KEY,PROD_HOST,PROD_PORT,PROD_USER,PROD_KNOWN_HOSTS` Secrets。
SSH Key 在服务器使用 forced command，只能调用本项目的部署脚本。
镜像经 SSH 传输并核对整个镜像归档的 SHA256 与版本标签，不在服务器保存 GitHub 管理凭据。

部署脚本阻止本服务的新 POST，等待任务结束，备份配置、账号和 SQLite，更新单个容器。
健康检查失败自动恢复原镜像配置。发布记录写入 `media-deployment.json`。
