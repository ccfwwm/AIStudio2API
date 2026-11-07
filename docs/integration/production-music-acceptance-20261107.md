# AIStudio2API 音乐生产验收（2026-11-07）

音乐页：<https://aistudio.aicodeme.xyz/new_music>。三款音乐模型均已接入持久化异步任务与 R2，
并在 sub2api 图片音频视频分组启用，统一按次 1.2，按后台现用计价单位。
本记录与 JSON 不包含密码、API Key、R2 密钥或管理令牌。

## 发布

- [PR #5](https://github.com/ccfwwm/AIStudio2API/pull/5) 和 [PR #6](https://github.com/ccfwwm/AIStudio2API/pull/6) 已合并。
- 生产 revision：`047b3548bffa69e2373ea1bd58ea4dcbbeb1a4c0`。
- 镜像：`ghcr.io/ccfwwm/aistudio2api:sha-047b3548bffa69e2373ea1bd58ea4dcbbeb1a4c0`。
- Image ID：`sha256:ba3bced6ce4ec2ea3d7909e3c90a8d9c2ce42a1df448708843551f74d7c9e1ab`。
- [GitHub 自动部署流水线](https://github.com/ccfwwm/AIStudio2API/actions/runs/42330539704)的后端测试、Windows vet、前端构建、类型、lint、格式检查、镜像及部署全部通过。
- 备份：`/opt/aistudio2api/backups/20261107T025242Z`。
- 40 个原有容器中仅 AIStudio2API 被替换；其余 39 个的 ID、启动时间、镜像引用一致。共享 Docker 网络和公网健康检查通过。
- sub2api 只更新模板、模型能力、绑定、白名单和音乐定价，未修改源码、重建或重启。
- 继续使用独立的 `media-tasks.db`；未新增 PostgreSQL 数据库。

## 直接生成

| 模型 | 任务 ID | 输出 | 浏览器实测时长 |
| --- | --- | --- | --- |
| lyria-3.5 | aud_O5E3PJYH7VZE3Z24ZOOX5RE3VQ | WAV | 61.910 秒 |
| lyria-3-pro-preview | aud_6ROQQVUES37AGZ57D5M7F2HW32 | MP3 | 59.768 秒 |
| lyria-3-clip-preview | aud_EDFPSA5OHXME5JUU6YMTSZHGLW | WAV | 30.772 秒 |

提交在 0.24–0.32 秒内返回 HTTP 202。三款均确认重复幂等提交得到同一 ID、
按幂等键恢复成功、冲突返回 409。Clip 使用 Gemini 原生 async=true 与 TEXT+AUDIO，
另两款使用 /v1/audio/generations；URL 和 Base64 文件一致。
三款实际音频均为 44.1 kHz 双声道，WAV/MP3 解码信息正常。

R2 文件位于 aistudio2api/audios/，CDN MIME、长度与 SHA256 均匹配任务。
保留期恰为完成后 15 天，Cache-Control 为 no-store；鉴权下载支持 Range 206，无凭据返回 401。

## sub2api

| 模型 | sub2api 任务 ID | 实际时长 | 单次结算 |
| --- | --- | --- | --- |
| lyria-3.5 | mt_6adad51d-2291-4d94-a957-bb5d911b5107 | 56.372 秒 | 1.2 |
| lyria-3-pro-preview | mt_2ea68068-f61c-4a7c-b3ce-2095d21d6e88 | 60.682 秒 | 1.2 |
| lyria-3-clip-preview | mt_688036dd-9ebf-4399-8c53-4a3b5895bd9b | 29.179 秒 | 1.2 |

三款均通过公网 /v1/audio/generations 提交、/v1/tasks/{id} 查询和附件鉴权下载，
明确选中了 AIStudio 账号 2205。每个任务只有一个附件，附件与原始 R2 文件哈希一致，
reserve/all/release 各一条账本记录，reserve 与 all 为 1.2，release 为 0。
模板只从 output[] 提取结果，CDN 下载不携带上游凭据。

账号并发保留为 1。最初另外两款在首个任务运行时被本地并发保护返回 429，
没有提交上游；等待前一任务完成后串行提交成功，没有改变并发限制。
其他模型和费率保留，包括用户新增但尚未验证的 Nano Banana 2.1 禁用能力。

聊天格式 /v1/chat/completions 另以 Clip 实际验证：任务 `mt_1f286f14-4c6d-41d9-ba6d-f34e00b16a09`，
有序 system/user 消息与 text 内容块成功进入音乐任务，幂等提交返回同一 ID。
附件、R2 哈希、Range 与鉴权通过，账本仅一次结算 1.2。三款模型的 audio/chat_music 均已开放。
[聊天格式音乐结果](https://cdnimage.aicodeme.cn/aistudio2api/audios/2026/11/07/aud_WV7OLVAFSQV67DJRBDPE2ILEGY.wav)。

## 页面与回归

- 三款真实音频均从 CDN URL 播放并跳转到第 5 秒，复制得到实际 URL，鉴权下载字节数正确。
- 人为延迟 /api/config 2.5 秒后硬刷新，仍从服务端历史恢复任务与选中模型的可播放 URL，页面显示到期时间。
- 页面无未处理异常；浏览器所有 CDN 请求均未携带 Authorization、x-api-key 或 x-goog-api-key。
- 原有两款图片预览、复制、下载、硬刷新恢复通过；视频 1280×720、3.029333 秒播放、跳转至 1.5 秒、复制、下载及刷新恢复通过。
- 验收使用独立 Chrome 与临时 SSH SOCKS，未修改用户系统代理。

三款直接生成、音频入口和浏览器验收运行于 fe8d3fe；最终版本 047b354 仅补充消息输入校验与兼容，
前端及输出存储代码未变。最终发布后查询确认这些持久化任务仍可读取，并完成上述聊天入口真实生成。

## 能力边界

duration/seconds、标题、歌词、风格、BPM 作为提示指令；seed 进入原生生成配置。
本轮请求目标约 15 秒，直接生成实际约 61.91／59.77／30.77 秒，说明时长不能当作硬限制。
不裁剪或补齐文件。音视频参考、流式异步及未支持的格式明确拒绝。
重启恢复、上传不重生成、unknown、到期清理由共用任务引擎测试覆盖，生产未人为注入故障或推进到期时间。

样例 URL（完成后 15 天到期）：

- [lyria-3.5](https://cdnimage.aicodeme.cn/aistudio2api/audios/2026/11/07/aud_O5E3PJYH7VZE3Z24ZOOX5RE3VQ.wav)
- [lyria-3-pro-preview](https://cdnimage.aicodeme.cn/aistudio2api/audios/2026/11/07/aud_6ROQQVUES37AGZ57D5M7F2HW32.mp3)
- [lyria-3-clip-preview](https://cdnimage.aicodeme.cn/aistudio2api/audios/2026/11/07/aud_EDFPSA5OHXME5JUU6YMTSZHGLW.wav)

完整脱敏证据见同目录 production-music-acceptance-20261107.json。
生产原始证据保存在 /opt/aistudio2api/music-acceptance.json 和
/opt/aistudio2api/sub2api-music-acceptance.json，权限 0600。
