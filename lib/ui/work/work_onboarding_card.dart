import 'package:flutter/material.dart';

import '../../core/i18n.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/motion.dart';
import 'work_ssh_deploy_sheet.dart';

/// Empty-state onboarding experience shown inside [WorkPage] when no remote
/// server node has been paired yet.
///
/// Presents a crisp 3-agent overview for Codex CLI, Claude Code & OpenCode with
/// clean actions pointing to `/work/deploy` (Server Deployment Center) and
/// `/work/pair` (Node Connection).
class WorkOnboardingCard extends StatelessWidget {
  const WorkOnboardingCard({super.key, this.onConnectServer});

  final VoidCallback? onConnectServer;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final codexTint = workDeployAgentColor(context, WorkDeployAgent.codex);
    final claudeTint = workDeployAgentColor(context, WorkDeployAgent.claude);
    final opencodeTint = workDeployAgentColor(context, WorkDeployAgent.opencode);

    final steps = [
      (
        Icons.rocket_launch_outlined,
        t('1. 部署服务端实例', '1. Deploy a server instance'),
        t(
          '通过 SSH 自动部署或手动脚本，在 Linux / macOS / WSL2 部署 Codex CLI（:8443）、Claude Code（:8445）或 OpenCode（:8447），支持同机并存。',
          'Use SSH auto-deploy or shell scripts on Linux/macOS/WSL2 for Codex CLI (:8443), Claude Code (:8445), or OpenCode (:8447). All three can coexist.',
        ),
      ),
      (
        Icons.qr_code_scanner_rounded,
        t('2. 扫码或密钥安全配对', '2. Pair with QR or secret'),
        t(
          '核对自签 TLS 短指纹建立 E2EE 端到端加密，并按白名单同步本地模型配置。',
          'Verify TLS SPKI fingerprint for E2EE and sync selected local providers.',
        ),
      ),
      (
        Icons.bolt_rounded,
        t('3. 手机指挥与安全审批', '3. Direct & approve anywhere'),
        t(
          '查看任务计划胶囊、语法高亮 Diff 批注返工、L3 高危滑动审批与单端口预览。',
          'Track Mission Plans, review highlighted diffs, slide-approve L3 actions, and preview ports.',
        ),
      ),
    ];

    return SingleChildScrollView(
      key: const ValueKey('work-onboarding-scroll'),
      padding: EdgeInsets.fromLTRB(
        16,
        MediaQuery.paddingOf(context).top + kToolbarHeight + 16,
        16,
        24 + MediaQuery.paddingOf(context).bottom,
      ),
      child: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 620),
          child: EntranceFx(
            child: MewCard(
              borderRadius: MewRadius.rLg,
              padding: const EdgeInsets.all(20),
              color: Color.alphaBlend(scheme.primary.withValues(alpha: dark ? 0.10 : 0.05), mew.cardSurface),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      IconBadge(Icons.terminal_rounded, size: 44, iconSize: 22, color: scheme.primary),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              t('开启远端代理工作区', 'Remote Agentic Workspace'),
                              style: theme.textTheme.titleLarge?.copyWith(
                                fontWeight: FontWeight.w800,
                                letterSpacing: -0.3,
                              ),
                            ),
                            const SizedBox(height: 3),
                            Text(
                              t(
                                '把你自己的服务器变成随时在线的移动端 Codex CLI、Claude Code 与 OpenCode 工作台',
                                'Turn your own server into a mobile-first Codex CLI, Claude Code & OpenCode workspace',
                              ),
                              style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.35),
                            ),
                          ],
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 14),
                  Wrap(
                    spacing: 8,
                    runSpacing: 6,
                    children: [
                      MewPillBadge(
                        label: 'Codex CLI (:8443)',
                        icon: workDeployAgentIcon(WorkDeployAgent.codex),
                        color: codexTint,
                        compact: true,
                      ),
                      MewPillBadge(
                        label: 'Claude Code (:8445)',
                        icon: workDeployAgentIcon(WorkDeployAgent.claude),
                        color: claudeTint,
                        compact: true,
                      ),
                      MewPillBadge(
                        label: 'OpenCode (:8447)',
                        icon: workDeployAgentIcon(WorkDeployAgent.opencode),
                        color: opencodeTint,
                        compact: true,
                      ),
                    ],
                  ),
                  const SizedBox(height: 18),
                  for (var i = 0; i < steps.length; i++) ...[
                    Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Container(
                          width: 30,
                          height: 30,
                          decoration: BoxDecoration(
                            color: scheme.primary.withValues(alpha: 0.12),
                            shape: BoxShape.circle,
                          ),
                          child: Icon(steps[i].$1, size: 16, color: scheme.primary),
                        ),
                        const SizedBox(width: 11),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(
                                steps[i].$2,
                                style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                              ),
                              const SizedBox(height: 2),
                              Text(
                                steps[i].$3,
                                style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
                              ),
                            ],
                          ),
                        ),
                      ],
                    ),
                    if (i < steps.length - 1) const SizedBox(height: 12),
                  ],
                  const SizedBox(height: 20),
                  LayoutBuilder(
                    builder: (context, constraints) {
                      final deployBtn = FilledButton.icon(
                        key: const ValueKey('work-onboarding-deploy'),
                        style: FilledButton.styleFrom(
                          padding: const EdgeInsets.symmetric(vertical: 13, horizontal: 16),
                          shape: const StadiumBorder(),
                        ),
                        onPressed: () => Navigator.of(context).pushNamed('/work/deploy'),
                        icon: const Icon(Icons.rocket_launch_rounded, size: 18),
                        label: Text(
                          t('部署新服务器（SSH / 脚本）', 'Deploy Server (SSH / Script)'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(fontWeight: FontWeight.w700),
                        ),
                      );
                      final connectBtn = OutlinedButton.icon(
                        key: const ValueKey('work-onboarding-connect'),
                        style: OutlinedButton.styleFrom(
                          padding: const EdgeInsets.symmetric(vertical: 13, horizontal: 16),
                          shape: const StadiumBorder(),
                        ),
                        onPressed: () {
                          if (onConnectServer != null) {
                            onConnectServer!();
                          } else {
                            Navigator.of(context).pushNamed('/work/pair');
                          }
                        },
                        icon: const Icon(Icons.qr_code_scanner_rounded, size: 18),
                        label: Text(
                          t('连接已有节点（扫码 / 密钥）', 'Connect Node (QR / Secret)'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: const TextStyle(fontWeight: FontWeight.w600),
                        ),
                      );

                      if (constraints.maxWidth >= 480) {
                        return Row(
                          children: [
                            Expanded(child: deployBtn),
                            const SizedBox(width: 10),
                            Expanded(child: connectBtn),
                          ],
                        );
                      }

                      return Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [deployBtn, const SizedBox(height: 8), connectBtn],
                      );
                    },
                  ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}
