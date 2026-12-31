import 'dart:async';

import 'package:flutter/material.dart';
import 'package:provider/provider.dart';

import '../../core/i18n.dart';
import '../../data/settings.dart';
import '../../state/settings_store.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import 'work_install_guide_card.dart';

/// Global Remote Work preferences: top-bar `>_` quick switch, built-in agent
/// defaults (approval policy including Full Bypass, reasoning effort, execution
/// tier), background Webhook alert templates (secrets stored via
/// `SettingsStore.saveWorkWebhookToken`), default download mirror, and a
/// shortcut to the standalone Server Deployment Center (`/work/deploy`).
class WorkPreferencesPage extends StatefulWidget {
  const WorkPreferencesPage({super.key});

  @override
  State<WorkPreferencesPage> createState() => _WorkPreferencesPageState();
}

class _WorkPreferencesPageState extends State<WorkPreferencesPage> {
  final TextEditingController _urlCtrl = TextEditingController();
  final TextEditingController _tokenCtrl = TextEditingController();
  final TextEditingController _chatIdCtrl = TextEditingController();
  final TextEditingController _customMirrorCtrl = TextEditingController();

  bool _hydrated = false;
  bool _obscureToken = true;
  bool _testingWebhook = false;
  bool _useCustomMirror = false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!_hydrated) {
      _hydrated = true;
      final store = context.read<SettingsStore>();
      final work = store.value.work;
      _urlCtrl.text = work.globalWebhook.url;
      _tokenCtrl.text = work.globalWebhook.token;
      _chatIdCtrl.text = work.globalWebhook.chatId;
      final prefix = work.preferredMirrorPrefix.trim();
      final matchesPreset = workMirrorPresets.any((p) => p.prefix == prefix);
      _useCustomMirror = prefix.isNotEmpty && !matchesPreset;
      if (_useCustomMirror) {
        _customMirrorCtrl.text = prefix;
      }
      unawaited(_loadStoredWebhookToken(store));
    }
  }

  Future<void> _loadStoredWebhookToken(SettingsStore store) async {
    final stored = await store.getWorkWebhookToken();
    if (!mounted) return;
    if (stored.isNotEmpty && _tokenCtrl.text.isEmpty) {
      setState(() => _tokenCtrl.text = stored);
    }
  }

  @override
  void dispose() {
    _urlCtrl.dispose();
    _tokenCtrl.dispose();
    _chatIdCtrl.dispose();
    _customMirrorCtrl.dispose();
    super.dispose();
  }

  void _saveWebhookFields(SettingsStore store) {
    final nextUrl = _urlCtrl.text.trim();
    final nextChatId = _chatIdCtrl.text.trim();
    store.update(
      (s) => s.copyWith(
        work: s.work.copyWith(
          globalWebhook: s.work.globalWebhook.copyWith(url: nextUrl, chatId: nextChatId),
        ),
      ),
    );
  }

  Future<void> _saveWebhookToken(SettingsStore store, {bool notify = false}) async {
    final token = _tokenCtrl.text.trim();
    await store.saveWorkWebhookToken(token);
    if (notify && mounted) {
      toast(context, t('Webhook 密钥已加密保存', 'Webhook secret saved securely'));
    }
  }

  void _saveMirrorPrefix(SettingsStore store, String raw) {
    final trimmed = raw.trim();
    final normalized = trimmed.isEmpty ? '' : (trimmed.endsWith('/') ? trimmed : '$trimmed/');
    store.update((s) => s.copyWith(work: s.work.copyWith(preferredMirrorPrefix: normalized)));
  }

  Future<void> _sendTestWebhook(SettingsStore store, WorkAppState work) async {
    if (_testingWebhook || work.nodes.isEmpty) return;
    setState(() => _testingWebhook = true);
    try {
      _saveWebhookFields(store);
      await _saveWebhookToken(store);
      final targetNode = work.activeNode ?? work.nodes.first;
      final cfg = WorkWebhookConfig.fromSettings(store.value.work.globalWebhook).copyWith(enabled: true);
      await work.sendTestWebhook(targetNode.id, webhook: cfg);
      if (mounted) {
        toast(context, t('已通过「${targetNode.name}」发送测试提醒', 'Sent test alert via "${targetNode.name}"'));
      }
    } catch (e) {
      if (mounted) toast(context, t('发送测试提醒失败：$e', 'Failed to send test alert: $e'), error: true);
    } finally {
      if (mounted) setState(() => _testingWebhook = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final store = context.watch<SettingsStore>();
    final workPrefs = store.value.work;
    final webhook = workPrefs.globalWebhook;
    final workState = maybeWatchWorkState(context);
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);

    final activeEngine = workState?.activeNode?.codingEngine ?? WorkCodingEngine.codex;
    final rawEffort = WorkReasoningEffort.fromWire(workPrefs.defaultReasoningEffort);
    final rawTier = WorkExecutionTier.fromWire(workPrefs.defaultExecutionTier);
    final activePolicy = WorkApprovalPolicy.fromWire(workPrefs.defaultApprovalPolicy);
    final activeEffort = WorkReasoningEffort.displayEffortForEngine(rawEffort, rawTier, activeEngine.id);
    final availableEfforts = WorkReasoningEffort.availableEffortsFor(engineId: activeEngine.id);
    final ultraCodeEnabled = rawTier == WorkExecutionTier.ultra;
    final showUltraAccent = activeEffort.isUltra || (activeEngine.supportsMultiAgentSwitch && ultraCodeEnabled);
    final selectedMirrorValue = _useCustomMirror
        ? '_custom'
        : (workMirrorPresets.any((p) => p.prefix == workPrefs.preferredMirrorPrefix)
              ? workPrefs.preferredMirrorPrefix
              : '_custom');
    final webhookProvider = WorkWebhookSettings.supportedProviders.contains(webhook.provider)
        ? webhook.provider
        : 'bark';

    return Scaffold(
      appBar: AppBar(title: Text(t('Agent 策略与工作偏好', 'Agent Policy & Preferences'))),
      body: ListView(
        padding: const EdgeInsets.only(bottom: 44),
        children: [
          // Section 1: Entry, Policy, Engine-Adapted Effort & UltraCode
          SettingsGroup(
            index: 0,
            title: t(
              'Codex CLI / Claude Code / OpenCode 默认策略与档位',
              'Codex CLI / Claude Code / OpenCode policy & defaults',
            ),
            children: [
              ListTile(
                leading: IconBadge(
                  showUltraAccent ? Icons.auto_awesome_rounded : Icons.psychology_outlined,
                  color: showUltraAccent ? const Color(0xFFB35F2C) : null,
                ),
                title: Text(t('默认模式档位', 'Default level')),
                subtitle: Text(
                  activeEngine.supportsMultiAgentSwitch && ultraCodeEnabled
                      ? '${t(activeEffort.descZh, activeEffort.descEn)} · ${activeEngine.multiAgentModeName}'
                      : t(activeEffort.descZh, activeEffort.descEn),
                ),
                trailing: MewDropdownButton<WorkReasoningEffort>(
                  key: const ValueKey('work-pref-reasoning-dropdown'),
                  compact: true,
                  title: null,
                  tint: showUltraAccent ? const Color(0xFFB35F2C) : null,
                  value: activeEffort,
                  labelOverride: availableEfforts.contains(activeEffort) ? null : activeEffort.label,
                  options: [
                    for (final effort in availableEfforts)
                      MewDropdownOption<WorkReasoningEffort>(
                        value: effort,
                        label: effort.label,
                        subtitle: t(effort.descZh, effort.descEn),
                        accentColor: effort.isUltra ? const Color(0xFFB35F2C) : null,
                        icon: effort.isUltra ? Icons.auto_awesome_rounded : Icons.bolt_outlined,
                      ),
                  ],
                  onChanged: (v) => store.update(
                    (s) => s.copyWith(
                      work: s.work.copyWith(
                        defaultReasoningEffort: v.wire,
                        defaultExecutionTier: activeEngine.supportsMultiAgentSwitch
                            ? s.work.defaultExecutionTier
                            : v.impliedExecutionTier.wire,
                      ),
                    ),
                  ),
                ),
              ),
              SwitchListTile(
                key: const ValueKey('work-pref-ultracode-switch'),
                secondary: IconBadge(
                  ultraCodeEnabled ? Icons.auto_awesome_rounded : Icons.hub_outlined,
                  color: ultraCodeEnabled ? const Color(0xFFB35F2C) : null,
                ),
                title: Wrap(
                  spacing: 6,
                  runSpacing: 4,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    Text(
                      activeEngine.multiAgentModeName,
                      style: theme.textTheme.bodyLarge?.copyWith(fontWeight: FontWeight.w600),
                    ),
                    MewPillBadge(
                      label: activeEngine.isOpenCode ? 'OPENCODE SWARM' : 'MULTI-AGENT',
                      color: ultraCodeEnabled ? const Color(0xFFB35F2C) : scheme.onSurfaceVariant,
                      compact: true,
                    ),
                  ],
                ),
                subtitle: Text(
                  activeEngine.supportsMultiAgentSwitch
                      ? activeEngine.multiAgentSubtitle(zh: I18n.isZh)
                      : t(
                          '默认开启多智能体协同编排（独立于 Claude Code / OpenCode 推理强度）',
                          'Default multi-agent orchestration (independent of Claude Code / OpenCode effort)',
                        ),
                ),
                value: ultraCodeEnabled,
                onChanged: (enabled) => store.update((s) {
                  final nextTier = enabled ? WorkExecutionTier.ultra : WorkExecutionTier.standard;
                  final currentEffort = WorkReasoningEffort.fromWire(s.work.defaultReasoningEffort);
                  final preservedEffort = (!enabled && currentEffort.isUltra)
                      ? WorkReasoningEffort.high
                      : (activeEngine.supportsMultiAgentSwitch && currentEffort.isUltra
                            ? WorkReasoningEffort.high
                            : currentEffort);
                  return s.copyWith(
                    work: s.work.copyWith(
                      defaultExecutionTier: nextTier.wire,
                      defaultReasoningEffort: preservedEffort.wire,
                    ),
                  );
                }),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 14),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      t('全局默认审批策略', 'Global default approval policy'),
                      style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w600),
                    ),
                    const SizedBox(height: 4),
                    Text(
                      _policyDescription(activePolicy),
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
                    ),
                    const SizedBox(height: 10),
                    _ApprovalPolicyGrid(
                      key: const ValueKey('work-pref-policy-segment'),
                      selected: activePolicy,
                      onSelected: (p) =>
                          store.update((s) => s.copyWith(work: s.work.copyWith(defaultApprovalPolicy: p.wire))),
                    ),
                    if (activePolicy == WorkApprovalPolicy.fullBypass) ...[
                      const SizedBox(height: 10),
                      Container(
                        key: const ValueKey('work-pref-fullbypass-warning'),
                        padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 10),
                        decoration: BoxDecoration(
                          color: mew.warning.withValues(alpha: 0.14),
                          borderRadius: MewRadius.rSm,
                          border: Border.all(color: mew.warning.withValues(alpha: 0.45)),
                        ),
                        child: Row(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Icon(Icons.warning_amber_rounded, size: 18, color: mew.warning),
                            const SizedBox(width: 8),
                            Expanded(
                              child: Text(
                                t(
                                  '高风险提示：完全放行（Full Bypass）下 L0–L3 所有读写、联网与破坏性命令都将直接自动执行，不再向手机请求确认。仅建议在隔离容器或临时云电脑使用。',
                                  'High risk: Full Bypass auto-executes all L0–L3 actions (including destructive commands) without prompting. Use only inside isolated containers or disposable cloud boxes.',
                                ),
                                style: theme.textTheme.labelSmall?.copyWith(
                                  color: scheme.onSurface,
                                  height: 1.4,
                                  fontWeight: FontWeight.w500,
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                    ],
                  ],
                ),
              ),
            ],
          ),

          // Section 2: Global Background Webhook Alerts
          SettingsGroup(
            index: 1,
            title: t('全局后台提醒 Webhook', 'Global background alert webhook'),
            footer: t(
              '当远端任务等待审批、发生错误或长时间运行完毕时，由远端节点直推提醒至手机。Webhook 密钥独立写入安全存储，不落入明文配置文件。',
              'Remote nodes push alerts when approvals are needed or long runs finish. Webhook secrets are stored in secure storage, never plaintext JSON.',
            ),
            children: [
              SwitchListTile(
                key: const ValueKey('work-pref-webhook-enabled'),
                secondary: const IconBadge(Icons.notifications_active_outlined),
                title: Text(t('启用全局 Webhook 提醒', 'Enable global webhook alerts')),
                subtitle: Text(
                  webhook.configured
                      ? t(
                          '已就绪 · ${_webhookProviderLabel(webhook.provider)}',
                          'Ready · ${_webhookProviderLabel(webhook.provider)}',
                        )
                      : t(
                          '支持 Bark / ntfy / Gotify / Telegram / PushDeer / 自定义',
                          'Supports Bark / ntfy / Gotify / Telegram / PushDeer / Custom',
                        ),
                ),
                value: webhook.enabled,
                onChanged: (v) => store.update(
                  (s) => s.copyWith(
                    work: s.work.copyWith(globalWebhook: s.work.globalWebhook.copyWith(enabled: v)),
                  ),
                ),
              ),
              ListTile(
                leading: const IconBadge(Icons.hub_outlined),
                title: Text(t('推送模板', 'Provider template')),
                trailing: MewDropdownButton<String>(
                  key: const ValueKey('work-pref-webhook-provider'),
                  compact: true,
                  title: t('推送模板', 'Provider template'),
                  value: webhookProvider,
                  options: [
                    for (final provider in WorkWebhookSettings.supportedProviders)
                      MewDropdownOption<String>(value: provider, label: _webhookProviderLabel(provider)),
                  ],
                  onChanged: (v) => store.update(
                    (s) => s.copyWith(
                      work: s.work.copyWith(globalWebhook: s.work.globalWebhook.copyWith(provider: v)),
                    ),
                  ),
                ),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 8),
                child: Focus(
                  onFocusChange: (focused) {
                    if (!focused) _saveWebhookFields(store);
                  },
                  child: TextField(
                    key: const ValueKey('work-pref-webhook-url'),
                    controller: _urlCtrl,
                    autocorrect: false,
                    keyboardType: TextInputType.url,
                    decoration: InputDecoration(
                      labelText: t('推送地址 / Webhook URL', 'Endpoint / Webhook URL'),
                      hintText: _webhookUrlHint(webhook.provider),
                    ),
                    onSubmitted: (_) => _saveWebhookFields(store),
                  ),
                ),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                child: Focus(
                  onFocusChange: (focused) {
                    if (!focused) unawaited(_saveWebhookToken(store));
                  },
                  child: TextField(
                    key: const ValueKey('work-pref-webhook-token'),
                    controller: _tokenCtrl,
                    obscureText: _obscureToken,
                    autocorrect: false,
                    enableSuggestions: false,
                    decoration: InputDecoration(
                      labelText: webhook.provider == 'telegram'
                          ? t('Telegram Bot Token', 'Telegram Bot Token')
                          : t('访问密钥 / Bearer Token（安全存储）', 'Secret / Bearer Token (secure storage)'),
                      hintText: webhook.provider == 'telegram'
                          ? '123456:ABC-DEF...'
                          : t('可选，独立加密保存', 'Optional, stored encrypted'),
                      suffixIcon: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          IconButton(
                            tooltip: t('保存密钥', 'Save secret'),
                            icon: const Icon(Icons.check_rounded, size: 19),
                            onPressed: () => _saveWebhookToken(store, notify: true),
                          ),
                          IconButton(
                            tooltip: _obscureToken ? t('显示', 'Show') : t('隐藏', 'Hide'),
                            icon: Icon(
                              _obscureToken ? Icons.visibility_outlined : Icons.visibility_off_outlined,
                              size: 19,
                            ),
                            onPressed: () => setState(() => _obscureToken = !_obscureToken),
                          ),
                        ],
                      ),
                    ),
                    onSubmitted: (_) => unawaited(_saveWebhookToken(store, notify: true)),
                  ),
                ),
              ),
              if (webhook.provider == 'telegram')
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                  child: Focus(
                    onFocusChange: (focused) {
                      if (!focused) _saveWebhookFields(store);
                    },
                    child: TextField(
                      key: const ValueKey('work-pref-webhook-chatid'),
                      controller: _chatIdCtrl,
                      autocorrect: false,
                      decoration: const InputDecoration(labelText: 'Telegram Chat ID', hintText: '-1001234567890'),
                      onSubmitted: (_) => _saveWebhookFields(store),
                    ),
                  ),
                ),
              if (workState != null && workState.nodes.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 6, 16, 12),
                  child: SizedBox(
                    width: double.infinity,
                    child: OutlinedButton.icon(
                      key: const ValueKey('work-pref-test-webhook-btn'),
                      onPressed: _testingWebhook ? null : () => _sendTestWebhook(store, workState),
                      icon: _testingWebhook
                          ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                          : const Icon(Icons.send_rounded, size: 17),
                      label: Text(t('发送测试提醒', 'Send test notification')),
                    ),
                  ),
                ),
            ],
          ),

          // Section 3: Default Download Mirror Prefix
          SettingsGroup(
            index: 2,
            title: t('国内默认镜像源', 'Default download mirror'),
            footer: t(
              '用于生成服务器端一键安装命令以及远端节点在线检查/热更 WorkPack 拓展包。',
              'Applied automatically to one-line server install commands and remote WorkPack updates.',
            ),
            children: [
              ListTile(
                leading: const IconBadge(Icons.rocket_launch_outlined),
                title: Text(t('镜像源预设', 'Mirror preset')),
                trailing: MewDropdownButton<String>(
                  key: const ValueKey('work-pref-mirror-dropdown'),
                  compact: true,
                  title: t('镜像源预设', 'Mirror preset'),
                  value: selectedMirrorValue,
                  options: [
                    for (final preset in workMirrorPresets)
                      MewDropdownOption<String>(
                        value: preset.prefix,
                        label: t(preset.labelZh, preset.labelEn),
                        icon: preset.prefix.isEmpty ? Icons.public_rounded : Icons.bolt_rounded,
                      ),
                    MewDropdownOption<String>(
                      value: '_custom',
                      label: t('自定义镜像前缀', 'Custom mirror prefix'),
                      icon: Icons.link_rounded,
                    ),
                  ],
                  onChanged: (v) {
                    if (v == '_custom') {
                      setState(() => _useCustomMirror = true);
                    } else {
                      setState(() => _useCustomMirror = false);
                      _saveMirrorPrefix(store, v);
                    }
                  },
                ),
              ),
              if (_useCustomMirror)
                Padding(
                  padding: const EdgeInsets.fromLTRB(16, 6, 16, 12),
                  child: Focus(
                    onFocusChange: (focused) {
                      if (!focused) _saveMirrorPrefix(store, _customMirrorCtrl.text);
                    },
                    child: TextField(
                      key: const ValueKey('work-pref-custom-mirror-field'),
                      controller: _customMirrorCtrl,
                      autocorrect: false,
                      keyboardType: TextInputType.url,
                      decoration: InputDecoration(
                        labelText: t('自定义镜像前缀 URL', 'Custom mirror prefix URL'),
                        hintText: 'https://mirror.example.com/',
                      ),
                      onSubmitted: (v) => _saveMirrorPrefix(store, v),
                    ),
                  ),
                ),
            ],
          ),

          // Section 4: Collapsible One-Line Server Installer Shortcut
          SettingsGroup(
            index: 3,
            title: t('部署与文档', 'Deployment & docs'),
            children: [
              ListTile(
                key: const ValueKey('work-pref-github-tile'),
                leading: const IconBadge(Icons.code_rounded),
                title: Text(t('GitHub 集成与凭据同步', 'GitHub Integration & Sync')),
                subtitle: Text(
                  workPrefs.githubUsername.isNotEmpty
                      ? '@${workPrefs.githubUsername} · ${workPrefs.githubDefaultCloneDir}'
                      : t('配置 PAT 以克隆私有仓库与发起 PR', 'Configure PAT for private clone & PRs'),
                ),
                trailing: const Icon(Icons.chevron_right_rounded),
                onTap: () => Navigator.of(context).pushNamed('/work/github'),
              ),
              ListTile(
                key: const ValueKey('work-pref-deploy-center-tile'),
                leading: const IconBadge(Icons.rocket_launch_rounded),
                title: Text(t('服务器部署中心', 'Server Deploy Center')),
                subtitle: Text(
                  t(
                    'SSH 自动部署或手动脚本 · Codex CLI (:8443) / Claude Code (:8445) / OpenCode (:8447)',
                    'SSH auto-deploy or manual script · Codex CLI (:8443) / Claude Code (:8445) / OpenCode (:8447)',
                  ),
                ),
                trailing: const Icon(Icons.chevron_right_rounded),
                onTap: () => Navigator.of(context).pushNamed('/work/deploy'),
              ),
            ],
          ),
        ],
      ),
    );
  }

  String _policyDescription(WorkApprovalPolicy policy) => switch (policy) {
    WorkApprovalPolicy.plan => t(
      '仅分析与生成执行计划，任何改动与命令执行前均须手动放行。',
      'Plans only; requires approval before any change or command.',
    ),
    WorkApprovalPolicy.ask => t(
      '自动执行只读探索（L0），写入文件与执行命令前先请示你。',
      'Runs read-only checks automatically; asks before edits or commands.',
    ),
    WorkApprovalPolicy.sandboxAuto => t(
      '在沙箱隔离内自动执行常规研发与测试，仅高危操作（L3）需滑动确认。',
      'Runs standard coding/tests in sandbox; L3 destructive ops still require slide confirmation.',
    ),
    WorkApprovalPolicy.fullBypass => t(
      'L0–L3 全部操作直接自动执行，不弹出任何审批确认。',
      'All L0–L3 operations execute automatically without prompting.',
    ),
  };

  String _webhookProviderLabel(String provider) => switch (provider) {
    'bark' => 'Bark (iOS)',
    'ntfy' => 'ntfy',
    'gotify' => 'Gotify',
    'telegram' => 'Telegram Bot',
    'pushdeer' => 'PushDeer',
    'custom' => t('自定义 Webhook', 'Custom Webhook'),
    _ => provider,
  };

  String _webhookUrlHint(String provider) => switch (provider) {
    'bark' => 'https://api.day.app/YOUR_KEY',
    'ntfy' => 'https://ntfy.sh/your-topic',
    'gotify' => 'https://gotify.example.com/message',
    'telegram' => 'https://api.telegram.org (optional custom API)',
    'pushdeer' => 'https://api2.pushdeer.com/message/push',
    _ => 'https://hooks.example.com/mewhub',
  };
}

class _ApprovalPolicyGrid extends StatelessWidget {
  const _ApprovalPolicyGrid({super.key, required this.selected, required this.onSelected});

  final WorkApprovalPolicy selected;
  final ValueChanged<WorkApprovalPolicy> onSelected;

  @override
  Widget build(BuildContext context) {
    final items = <(WorkApprovalPolicy, String, IconData, bool)>[
      (WorkApprovalPolicy.plan, t('仅规划', 'Plan'), Icons.map_outlined, false),
      (WorkApprovalPolicy.ask, t('询问', 'Ask'), Icons.help_outline_rounded, false),
      (WorkApprovalPolicy.sandboxAuto, t('沙箱自动', 'Auto'), Icons.shield_outlined, false),
      (WorkApprovalPolicy.fullBypass, t('完全放行', 'Full Bypass'), Icons.warning_amber_rounded, true),
    ];

    Widget chip((WorkApprovalPolicy, String, IconData, bool) item) {
      final theme = Theme.of(context);
      final scheme = theme.colorScheme;
      final mew = MewThemeColors.of(context);
      final isSelected = selected == item.$1;
      final accent = item.$4 ? mew.warning : scheme.primary;
      return Expanded(
        child: Material(
          color: isSelected ? accent.withValues(alpha: item.$4 ? 0.16 : 0.12) : scheme.surfaceContainerLow,
          shape: RoundedRectangleBorder(
            borderRadius: MewRadius.rSm,
            side: BorderSide(color: isSelected ? accent : mew.cardBorder, width: isSelected ? 1.3 : 0.85),
          ),
          clipBehavior: Clip.antiAlias,
          child: InkWell(
            onTap: () => onSelected(item.$1),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 10),
              child: Row(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  Icon(item.$3, size: 16, color: isSelected ? accent : scheme.onSurfaceVariant),
                  const SizedBox(width: 6),
                  Flexible(
                    child: Text(
                      item.$2,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: theme.textTheme.labelMedium?.copyWith(
                        fontWeight: isSelected ? FontWeight.w700 : FontWeight.w500,
                        color: isSelected ? accent : scheme.onSurface,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ),
        ),
      );
    }

    return Column(
      children: [
        Row(children: [chip(items[0]), const SizedBox(width: 8), chip(items[1])]),
        const SizedBox(height: 8),
        Row(children: [chip(items[2]), const SizedBox(width: 8), chip(items[3])]),
      ],
    );
  }
}
