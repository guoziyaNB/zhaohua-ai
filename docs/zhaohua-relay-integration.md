# 朝花续写与余额功能来源

本项目基于 [MewHub](https://github.com/mizaawa/mewhub)（AGPL-3.0）制作朝花 AI 定制版。报错续写策略和朝花钱包查询规则参考自朝花自有项目 [dsh-relay-resume v1.3.0](https://github.com/guoziyaNB/dsh-relay-resume/tree/v1.3.0)（MIT License，Copyright (c) 2026 是小郭子呀）。原插件依赖 DSH Cordis 宿主，Flutter 客户端不能直接加载；此处为独立 Dart 移植，并未安装 npm 插件。

## 行为边界

- 只针对 HTTPS `newapi.zhaohua.fun` 上的朝花模型请求；不根据供应商显示名称猜测路由。
- 只有可恢复的终止错误才考虑最多三次“继续”；余额不足、鉴权、上下文限制、正常结束及手动停止不自动续发。首个回复前的网络重试与终止错误后的续写是两种机制，不能无限叠加。
- 钱包查询由用户主动触发；查询失败不能当余额零或作为续写错误的判定依据。不会将 API Key 放在源码、文档或交付包中。
- 测试使用本地模拟响应，不代表真实账户余额或 Android 真机端到端验证。

## 授权

项目整体继续按仓库根目录的 AGPL-3.0 提供；参考插件的 MIT 版权及许可原文见 [dsh-relay-resume-MIT.txt](dsh-relay-resume-MIT.txt)。本移植不改变上游 MewHub 的归属。
