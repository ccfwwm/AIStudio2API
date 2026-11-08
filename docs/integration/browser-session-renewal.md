# 独立会话导入与设备绑定会话续签

## 当前默认：本地 Python + Camoufox

本地助手 `google-pro-helper/batch` 的第 6 步现在由 Python 通过 WebDriver BiDi 直接调用本机 Camoufox，完成 Google 登录、AI Studio 启用和 Drive 授权。它上传 Cookie、localStorage 和完整指纹，不需要 AIStudio2API 主程序 EXE，也不执行套餐购买、绑卡或退订。

新账号通过配对接口注册；同邮箱账号通过 `PUT /api/accounts/{id}/session` 原地更新。上传前核对邮箱及认证 Cookie，拒绝带设备绑定标记的会话；远端启用、有模型且明确返回 `device_bound=false` 后才算成功，并关闭本机定期续签。Google 密码与 TOTP 不上传；本机代理不继承到远端，已有远端出口设置保留。

详细接口、运行依赖、同步时序和部署说明见 [本地助手文档](https://github.com/ccfwwm/google-pro-helper/blob/main/batch/docs/同步原理与部署维护.md)。

## 原地更新接口

`PUT /api/accounts/{id}/session` 接受配对导入的 `storage_state`、`auth_user` 和指纹等会话数据，必须通过管理员鉴权及 same-origin 检查；普通 API Key 和配对令牌不能调用。写入前核实 AI Studio 实际邮箱和模型目录；邮箱不符时保留原账号。

更新等待该账户活动请求释放，只重建该账户 Worker，保留启用状态、固定出口、资源绑定和历史媒体任务。成功后记录 `pairing_renewed_at`；账号摘要提供 `device_bound`。

## 旧 Chrome 设备绑定会话

Chrome 导出可能包含 `__Secure-1PSIDRTS` / `__Secure-3PSIDRTS`。长期 Cookie 未过期不代表服务器副本可用；Cookie 导出不包含原设备私钥，因此本机正常、服务器返回 401 可以同时发生。

旧账号保留原设备 Chrome 续签兼容路径：原 Windows 用户、原独立资料和账号代理打开 AI Studio，再上传已续签会话。默认 20 分钟，失败 2 分钟后重试；仅处理目标资料的占用，避免影响其他资料。迁移到独立 Camoufox 会话后不再运行该定期路径，也不使用 Chrome Cookie 覆盖独立会话。

## 有效性边界

独立会话不依赖原 Chrome 或本机助手持续在线，但 Google 仍可撤销会话。凭据错误、CAPTCHA、强制安全验证、邮箱不符、状态不明或远端不可用时停止并保留错误，不能以上传成功代替可用性验证。失效后重新运行同邮箱“Camoufox 登录并同步”，不删除账号重建。

管理员密码在助手使用 Windows DPAPI 保存；Google 密码、TOTP 仍属于本机敏感配置，不能认为全部已加密。配置、资料、截图和日志不提交仓库。
