# AIStudio2API 生产验收（2026-11-07）

服务地址：<https://aistudio.aicodeme.xyz>。图片和视频最终文件通过
`https://cdnimage.aicodeme.cn/aistudio2api/` 交付，保留期为完成后 15 天。
凭据由生产受限环境文件管理，本记录不包含密码或 API Key。

## 发布与隔离

- 应用 revision：`e5f22c1a380913a0a1e45637ed4eb932ae531641`。
- 镜像：`ghcr.io/ccfwwm/aistudio2api:sha-e5f22c1a380913a0a1e45637ed4eb932ae531641`。
- 生产 image ID：`sha256:e3de2759a4ee055c698dff4c44ea378cd3405749f34948e91c005b24e3c877ca`。
- Docker 归档 SHA256：`fc108e0abfd77167d893ca18e8433290330459192ef525422a13250208284412`。
- [GitHub 流水线](https://github.com/ccfwwm/AIStudio2API/actions/runs/42258335073)的前端构建、类型检查、lint、格式检查、后端测试、Windows vet、镜像构建和自动部署全部成功。
- 生产备份：`/opt/aistudio2api/backups/20261106T171418Z`。
- 新任务库：`/opt/aistudio2api/data/runtime/media-tasks.db`，未增加 PostgreSQL 数据库。
- 保留原域名、证书、端口、数据卷和共享 Docker 网络；两个容器间的双向健康请求均返回 200。其余 39 个容器的 ID、启动时间和镜像均与发布前一致。
- sub2api 仅通过管理 API 修改配置，未修改源码、重建或重启服务。

## 真实模型结果

直接调用 AIStudio2API：

| 场景 | 任务 ID | 结果 |
| --- | --- | --- |
| Flash 图片 1K | `img_6GFVQJPOXQ52INWVNXMNNR6KMW` | 1024×1024 JPEG |
| Pro 图片 1K、Gemini 原生兼容 | `img_SMWTQKBIJEKUCI2AVRL3GKZYN4` | 1024×1024 JPEG |
| Omni 文生视频，duration=3、seconds=9 | `vid_6NEQSCONNUZUYVW7KJ5RXN6LAT` | 1280×720 MP4，约 3 秒 |

提交约 0.24–0.29 秒返回 202。相同幂等键返回同一 ID，恢复查询可找回任务，
不同内容复用同一键返回 409。URL、Base64 和原生 TEXT+IMAGE 的文件内容一致。
CDN 完整文件的字节数、MIME 和 SHA256 与任务元数据一致；鉴权内容接口支持 206。
完成到到期时间恰为 15 天。

真实生成验收运行于 `2e08ff2`；最终版本的 API、任务引擎和模型生成代码与其一致，
后续修复集中于部署流程、页面配置加载、视频元数据事件处理，以及 Omni 视频能力识别。
最终发布后使用这些已保存的结果回归页面。

通过 sub2api 公网 `https://code.aicodeme.cn` 完整提交、查询、下载与结算：

| 场景 | sub2api 任务 ID | 结果 | 实际结算 |
| --- | --- | --- | --- |
| Flash 4K | `mt_9402fdfd-e98f-4d59-8219-b71850e44cba` | 4096×4096 JPEG，8,287,791 字节 | 0.2 |
| Pro 参考图编辑 | `mt_5cac8478-cc77-4fd6-993d-863bba4b8975` | 1024×1024 JPEG，473,406 字节 | 0.2 |
| Omni 普通参考图视频 | `mt_67e84b91-1a17-435e-b377-584e7f8efd43` | 1280×720 MP4，1,471,626 字节，约 3 秒 | 1.2 |

每项均确认：专用账号 2205、一次幂等任务、一个附件、一次结算账本记录；
附件与原始 R2 文件 SHA256 一致，Range 返回 206，无鉴权下载返回 401。
参考图请求以 `images:[{url,role:"reference"}]` 进入上游，没有删除角色属性。

样例 URL（有保留期）：

- [Flash 4K 图片](https://cdnimage.aicodeme.cn/aistudio2api/images/2026/11/06/img_UN5ZL6AGU2UBBA3AQOJ7WT3P2W.jpg)
- [Pro 参考图编辑](https://cdnimage.aicodeme.cn/aistudio2api/images/2026/11/06/img_WCHZ5F3RJ6M4TYQSKAOERE2D4B.jpg)
- [Omni 参考图视频](https://cdnimage.aicodeme.cn/aistudio2api/videos/2026/11/06/vid_HTOK6UPRYCDIH3OZY23HCQ24M6.mp4)

## sub2api 配置

- 分组 66：`图片音频视频分组`；渠道 6。
- 专用账号 2205：`AIStudio R2 Async Media`，并发 1，优先级 0。
- 两款图片按次 0.2，视频保留既有按次 1.2，按后台现用计价单位。
- 分组白名单仅追加两款图片模型，原条目保留。
- 图片模板 `aistudio-image-async-v1` 和视频模板 `aistudio-video-async-v1` 均发布为版本 4。
- 三个专用绑定启用；相同模型优先使用本账号，其他供应商绑定保留。
- 如需明确选择某个供应商，可从 `/v1/media/capabilities` 获取其 `profile_id`，
  在统一媒体请求中传入 `public_profile_id`。本轮真实验收明确选中了 AIStudio profile。
- 模板只解析 `output[]`；CDN 下载不携带上游 API Key，轮询间隔 5 秒。

## 浏览器与结果页验收

最终生产版本使用独立 Chrome 会话验证，复用已生成的文件，没有新增付费生成：

- 两款图片均实际解码为 1024×1024，页面显示原始 CDN URL 和到期时间；复制内容与任务 URL 一致，下载为正确的 JPEG 扩展名，Flash 文件为 532,159 字节。
- 人为延迟 `/api/config` 2.5 秒后硬刷新，仍恢复两条图片任务。组件回归也确认：配置到达前不查询任务，配置到达后恢复一次。
- 视频从 R2 URL 播放，实际读取到 1280×720、3.029333 秒，播放后跳转至 1.5 秒成功；大图窗口提供原生播放控件。
- 视频复制得到原始 CDN URL，鉴权下载文件为 1,487,881 字节；硬刷新后恢复相同 URL 与到期时间，内容请求和 CDN Range 均成功。
- 浏览器实际点击参数下拉框，确认 Omni 时长为 3–10 秒，分辨率为 360p／720p／1080p／4k，比例为 16:9／9:16。
- 页面无未处理 JavaScript 异常；CDN 请求未携带 Authorization、x-api-key 或 x-goog-api-key。
- 浏览器运行于 Windows，通过临时 SSH SOCKS 连接生产网络，避免本机既有代理对 CDN 的连接干扰；不修改用户系统代理。

## 能力边界与恢复

音频参考、尾帧、视频编辑和续写仍明确拒绝，未宣称通过真实验证。
不支持的参数不会被静默丢弃或改为近似值。

排队恢复、上传失败不重生成、生成中断标记 unknown、归属隔离、登记对象清理及过期 410
由后端测试覆盖。生产真实请求未注入故障或人为推进 15 天，以免影响正常任务。
R2 测试对象的 PUT、HEAD、CDN 哈希和删除后 404 已验证；不更改桶级生命周期。

生产详细证据分别保存于 `/opt/aistudio2api/media-acceptance.json` 与
`/opt/aistudio2api/sub2api-media-acceptance.json`，权限 0600。
