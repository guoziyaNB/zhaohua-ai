import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:provider/provider.dart';
import 'package:url_launcher/url_launcher.dart';

import '../../core/i18n.dart';
import '../../state/settings_store.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';
import '../widgets/mew_dropdown.dart';
import '../widgets/motion.dart';
import 'work_server_deploy_page.dart';
import 'work_ssh_deploy_sheet.dart';

/// Safely watches [WorkAppState] when present in the widget tree, returning
/// `null` in legacy or isolated test trees where Work Mode is not injected.
WorkAppState? maybeWatchWorkState(BuildContext context) {
  try {
    return context.watch<WorkAppState>();
  } on ProviderNotFoundException {
    return null;
  }
}

/// Safely reads [WorkAppState] without subscribing, returning `null` if absent.
WorkAppState? maybeReadWorkState(BuildContext context) {
  try {
    return context.read<WorkAppState>();
  } on ProviderNotFoundException {
    return null;
  }
}

/// Safely reads [SettingsStore] without subscribing, returning `null` if absent.
SettingsStore? maybeReadSettingsStore(BuildContext context) {
  try {
    return context.read<SettingsStore>();
  } on ProviderNotFoundException {
    return null;
  }
}

/// Opens an external documentation or repository link in the system browser and
/// reports failures gracefully without throwing.
Future<void> openWorkExternalUrl(BuildContext context, String url, {String? errorLabel}) async {
  try {
    final opened = await launchUrl(Uri.parse(url), mode: LaunchMode.externalApplication);
    if (!opened && context.mounted) {
      toast(context, errorLabel ?? t('无法打开外部链接', 'Could not open external link'), error: true);
    }
  } catch (_) {
    if (context.mounted) {
      toast(context, errorLabel ?? t('无法打开外部链接', 'Could not open external link'), error: true);
    }
  }
}

/// Bilingual label for a [WorkApprovalPolicy].
String workApprovalPolicyLabel(WorkApprovalPolicy policy) => switch (policy) {
  WorkApprovalPolicy.plan => t('仅规划（Plan）', 'Plan only'),
  WorkApprovalPolicy.ask => t('敏感前询问（Ask）', 'Ask first'),
  WorkApprovalPolicy.sandboxAuto => t('沙箱自动（Auto）', 'Sandbox auto'),
  WorkApprovalPolicy.fullBypass => t('完全放行（Full Bypass）', 'Full bypass'),
};

/// Bilingual short label for a wire approval policy string.
String workApprovalPolicyWireLabel(String wire) => workApprovalPolicyLabel(WorkApprovalPolicy.fromWire(wire));

/// Bilingual security isolation description for a [WorkSecurityTier].
String workSecurityTierDescription(WorkSecurityTier tier) => switch (tier) {
  WorkSecurityTier.tierS => t('Tier-S · 强隔离（容器 / 完整沙箱）', 'Tier-S · Strong isolation (Container / full sandbox)'),
  WorkSecurityTier.tierB => t('Tier-B · 标准隔离（工作区沙箱）', 'Tier-B · Standard isolation (Workspace sandbox)'),
  WorkSecurityTier.tierC => t('Tier-C · 降级隔离（仅主机进程限制）', 'Tier-C · Basic isolation (Host process limits only)'),
};

/// Semantic accent color for a [WorkSecurityTier].
Color workSecurityTierColor(BuildContext context, WorkSecurityTier tier) {
  final mew = MewThemeColors.of(context);
  final scheme = Theme.of(context).colorScheme;
  return switch (tier) {
    WorkSecurityTier.tierS => mew.success,
    WorkSecurityTier.tierB => scheme.primary,
    WorkSecurityTier.tierC => mew.warning,
  };
}

class _QuickCtlCommand {
  const _QuickCtlCommand({required this.command, required this.labelZh, required this.labelEn});

  final String command;
  final String labelZh;
  final String labelEn;
}

List<_QuickCtlCommand> _quickCtlCommandsFor(WorkDeployAgent agent) {
  final prefix = agent == WorkDeployAgent.codex ? 'mewhubctl' : 'mewhubctl --agent ${agent.wire}';
  return [
    _QuickCtlCommand(command: '$prefix status', labelZh: '查看服务状态与连接信息', labelEn: 'Daemon status & endpoint'),
    _QuickCtlCommand(command: '$prefix doctor', labelZh: '检查环境、沙箱与资源诊断', labelEn: 'Environment & sandbox diagnostics'),
    _QuickCtlCommand(command: '$prefix pair', labelZh: '重新打印配对二维码与指纹', labelEn: 'Show pairing QR & fingerprint'),
    _QuickCtlCommand(command: '$prefix key rotate', labelZh: '轮换公网访问密钥', labelEn: 'Rotate access secret'),
    _QuickCtlCommand(command: '$prefix upgrade', labelZh: '在线升级远端拓展包', labelEn: 'Upgrade remote WorkPack'),
    _QuickCtlCommand(command: '$prefix rollback', labelZh: '一键回滚上一版本', labelEn: 'Roll back previous version'),
  ];
}

/// In-app remote server deployment card featuring SSH One-Click Auto-Deploy
/// as the primary flow, paired with a collapsible manual CLI fallback,
/// management command cheat sheet, and GitHub documentation links.
class WorkInstallGuideCard extends StatefulWidget {
  const WorkInstallGuideCard({
    super.key,
    this.compact = false,
    this.initialMirrorPrefix,
    this.initialAgent = WorkDeployAgent.codex,
  });

  final bool compact;
  final String? initialMirrorPrefix;
  final WorkDeployAgent initialAgent;

  @override
  State<WorkInstallGuideCard> createState() => _WorkInstallGuideCardState();
}

class _WorkInstallGuideCardState extends State<WorkInstallGuideCard> {
  final TextEditingController _hostCtrl = TextEditingController();
  final TextEditingController _sshPortCtrl = TextEditingController(text: '22');
  final TextEditingController _userCtrl = TextEditingController(text: 'root');
  final TextEditingController _nodeNameCtrl = TextEditingController();
  final TextEditingController _keyCtrl = TextEditingController();
  final TextEditingController _passphraseCtrl = TextEditingController();
  final TextEditingController _passwordCtrl = TextEditingController();
  final TextEditingController _portCtrl = TextEditingController(text: '8443');
  final TextEditingController _domainCtrl = TextEditingController();

  late WorkDeployAgent _agent;
  bool _portManuallyEdited = false;
  WorkSshAuthMode _authMode = WorkSshAuthMode.privateKey;
  bool _obscurePassword = true;
  bool _obscurePassphrase = true;
  String? _sshError;

  late String _mirrorPrefix;
  bool _mirrorInitialized = false;
  bool _withDocker = false;
  bool _withDevTools = false;
  late bool _showParams = !widget.compact;
  bool _showManualCli = false;
  bool _showCheatSheet = false;
  bool _showGuideSteps = false;
  bool _copiedCommand = false;
  Timer? _copiedResetTimer;

  @override
  void initState() {
    super.initState();
    _agent = widget.initialAgent;
    _portCtrl.text = '${_agent.defaultPort}';
    _mirrorPrefix = _normalizeMirror(widget.initialMirrorPrefix ?? '');
    if (widget.initialMirrorPrefix != null) {
      _mirrorInitialized = true;
    }
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!_mirrorInitialized) {
      _mirrorInitialized = true;
      final store = maybeReadSettingsStore(context);
      final preferred = _normalizeMirror(store?.value.work.preferredMirrorPrefix ?? '');
      if (preferred.isNotEmpty) {
        _mirrorPrefix = preferred;
      }
    }
  }

  @override
  void didUpdateWidget(covariant WorkInstallGuideCard oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.initialMirrorPrefix != oldWidget.initialMirrorPrefix && widget.initialMirrorPrefix != null) {
      _mirrorPrefix = _normalizeMirror(widget.initialMirrorPrefix!);
    }
    if (widget.initialAgent != oldWidget.initialAgent) {
      _agent = widget.initialAgent;
      if (!_portManuallyEdited) {
        _portCtrl.text = '${_agent.defaultPort}';
      }
    }
  }

  @override
  void dispose() {
    _copiedResetTimer?.cancel();
    _hostCtrl.dispose();
    _sshPortCtrl.dispose();
    _userCtrl.dispose();
    _nodeNameCtrl.dispose();
    _keyCtrl.dispose();
    _passphraseCtrl.dispose();
    _passwordCtrl.dispose();
    _portCtrl.dispose();
    _domainCtrl.dispose();
    super.dispose();
  }

  static String _normalizeMirror(String raw) {
    final trimmed = raw.trim();
    if (trimmed.isEmpty) return '';
    return trimmed.endsWith('/') ? trimmed : '$trimmed/';
  }

  int get _resolvedPort {
    final parsed = int.tryParse(_portCtrl.text.trim());
    if (parsed == null || parsed < 1 || parsed > 65535) return _agent.defaultPort;
    return parsed;
  }

  String? get _portWarning => workDeployPortConflictWarning(_agent, _resolvedPort);

  void _selectAgent(WorkDeployAgent next) {
    if (next == _agent) return;
    setState(() {
      _agent = next;
      if (!_portManuallyEdited) {
        _portCtrl.text = '${next.defaultPort}';
      }
      _sshError = null;
    });
  }

  String get _installCommand => buildInstallCommand(
    agent: _agent,
    port: _resolvedPort,
    domain: _domainCtrl.text.trim().isEmpty ? null : _domainCtrl.text.trim(),
    mirrorPrefix: _mirrorPrefix.isEmpty ? null : _mirrorPrefix,
    withDocker: _withDocker,
    withDevTools: _withDevTools,
  );

  Future<void> _copyCommand(String cmd, {bool isMainInstall = false}) async {
    await Clipboard.setData(ClipboardData(text: cmd));
    unawaited(HapticFeedback.lightImpact());
    if (!mounted) return;
    if (isMainInstall) {
      _copiedResetTimer?.cancel();
      setState(() => _copiedCommand = true);
      _copiedResetTimer = Timer(const Duration(seconds: 2), () {
        if (mounted) setState(() => _copiedCommand = false);
      });
      toast(context, t('已复制一键安装命令，请粘贴到服务器 SSH 终端执行', 'Copied install command — paste in your server SSH terminal'));
    } else {
      toast(context, t('已复制命令：$cmd', 'Copied: $cmd'));
    }
  }

  Future<void> _importKey() async {
    final pem = await pickSshPrivateKeyPem(context);
    if (pem == null || !mounted) return;
    setState(() {
      _keyCtrl.text = pem;
      _sshError = null;
    });
    toast(context, t('已导入 SSH 私钥文件', 'Imported SSH private key'));
  }

  Future<void> _launchSshAutoDeploy() async {
    final host = _hostCtrl.text.trim();
    if (host.isEmpty) {
      setState(() => _sshError = t('请填写服务器 IP 或域名', 'Enter server IP or hostname'));
      return;
    }
    final sshPort = int.tryParse(_sshPortCtrl.text.trim());
    if (sshPort == null || sshPort < 1 || sshPort > 65535) {
      setState(() => _sshError = t('SSH 端口须在 1–65535 之间', 'SSH port must be 1–65535'));
      return;
    }
    if (_authMode == WorkSshAuthMode.privateKey && _keyCtrl.text.trim().isEmpty) {
      setState(() => _sshError = t('请粘贴或导入 SSH 私钥（PEM）', 'Paste or import an SSH private key (PEM)'));
      return;
    }
    if (_authMode == WorkSshAuthMode.password && _passwordCtrl.text.isEmpty) {
      setState(() => _sshError = t('请填写 SSH 登录密码', 'Enter the SSH password'));
      return;
    }

    setState(() => _sshError = null);
    final config = WorkSshDeployConfig(
      host: host,
      sshPort: sshPort,
      username: _userCtrl.text.trim().isEmpty ? 'root' : _userCtrl.text.trim(),
      authMode: _authMode,
      password: _authMode == WorkSshAuthMode.password ? _passwordCtrl.text : '',
      privateKeyPem: _authMode == WorkSshAuthMode.privateKey ? _keyCtrl.text.trim() : '',
      passphrase: _authMode == WorkSshAuthMode.privateKey ? _passphraseCtrl.text : '',
      agent: _agent,
      listenPort: _resolvedPort,
      domain: _domainCtrl.text.trim(),
      mirrorPrefix: _mirrorPrefix,
      withDocker: _withDocker,
      withDevTools: _withDevTools,
      nodeName: _nodeNameCtrl.text.trim(),
    );
    await showWorkSshDeploySheet(context, initialConfig: config, initialAgent: _agent, autoStart: true);
  }

  List<MewDropdownOption<String>> _mirrorOptions() {
    final items = <MewDropdownOption<String>>[
      for (final preset in workMirrorPresets)
        MewDropdownOption<String>(
          value: preset.prefix,
          label: t(preset.labelZh, preset.labelEn),
          icon: preset.prefix.isEmpty ? Icons.public_rounded : Icons.bolt_rounded,
        ),
    ];
    final known = workMirrorPresets.any((p) => p.prefix == _mirrorPrefix);
    if (!known && _mirrorPrefix.isNotEmpty) {
      items.add(
        MewDropdownOption<String>(
          value: _mirrorPrefix,
          label: t('自定义镜像：$_mirrorPrefix', 'Custom: $_mirrorPrefix'),
          icon: Icons.link_rounded,
        ),
      );
    }
    return items;
  }

  Widget _collapsible(BuildContext context, {required Widget child}) {
    if (MewMotion.reduceMotion(context)) return child;
    return AnimatedSize(
      duration: MewMotion.fast,
      curve: MewMotion.decelerate,
      alignment: Alignment.topCenter,
      child: child,
    );
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;
    final cmd = _installCommand;

    return MewCard(
      padding: EdgeInsets.all(widget.compact ? 14 : 16),
      borderRadius: MewRadius.rLg,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          // Primary Header: SSH One-Click Auto-Deploy
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              IconBadge(Icons.rocket_launch_rounded, color: scheme.primary, size: widget.compact ? 34 : 38),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Expanded(
                          child: Text(
                            t('SSH 一键自动部署', 'Auto-Deploy via SSH'),
                            style: theme.textTheme.titleSmall?.copyWith(fontWeight: FontWeight.w700),
                          ),
                        ),
                        const SizedBox(width: 6),
                        MewPillBadge(label: t('推荐', 'Primary'), compact: true, color: scheme.primary),
                      ],
                    ),
                    const SizedBox(height: 3),
                    Text(
                      t(
                        '填入服务器 SSH 凭据，自动安装 mewhubd 与 ${_agent.displayName} 并免扫码完成端到端配对。凭据仅驻留内存。',
                        'Connect via SSH to auto-install mewhubd & ${_agent.displayName} and pair securely without scanning QR codes.',
                      ),
                      style: theme.textTheme.bodySmall?.copyWith(color: scheme.onSurfaceVariant, height: 1.4),
                    ),
                  ],
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),
          Wrap(
            spacing: 8,
            runSpacing: 6,
            children: [
              for (final option in WorkDeployAgent.values)
                ChoiceChip(
                  key: ValueKey('install-agent-chip-${option.wire}'),
                  visualDensity: VisualDensity.compact,
                  selected: _agent == option,
                  showCheckmark: false,
                  avatar: Icon(
                    workDeployAgentIcon(option),
                    size: 15,
                    color: _agent == option ? workDeployAgentColor(context, option) : scheme.onSurfaceVariant,
                  ),
                  label: Text('${option.displayName} :${option.defaultPort}'),
                  onSelected: (_) => _selectAgent(option),
                ),
            ],
          ),
          const SizedBox(height: 10),

          // SSH Host / Port / Username / Optional Node Name
          Row(
            children: [
              Expanded(
                flex: 5,
                child: TextField(
                  key: const ValueKey('install-ssh-host-field'),
                  controller: _hostCtrl,
                  autocorrect: false,
                  keyboardType: TextInputType.url,
                  textInputAction: TextInputAction.next,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('服务器 IP / 域名', 'Server IP / Host'),
                    hintText: '203.0.113.10',
                    prefixIcon: const Icon(Icons.dns_outlined, size: 18),
                  ),
                ),
              ),
              const SizedBox(width: 8),
              Expanded(
                flex: 2,
                child: TextField(
                  key: const ValueKey('install-ssh-port-field'),
                  controller: _sshPortCtrl,
                  keyboardType: TextInputType.number,
                  inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                  textInputAction: TextInputAction.next,
                  decoration: InputDecoration(isDense: true, labelText: t('SSH 端口', 'Port'), hintText: '22'),
                ),
              ),
            ],
          ),
          const SizedBox(height: 8),
          Row(
            children: [
              Expanded(
                child: TextField(
                  key: const ValueKey('install-ssh-user-field'),
                  controller: _userCtrl,
                  autocorrect: false,
                  textInputAction: TextInputAction.next,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('用户名', 'Username'),
                    hintText: 'root',
                    prefixIcon: const Icon(Icons.person_outline_rounded, size: 18),
                  ),
                ),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: TextField(
                  key: const ValueKey('install-ssh-nodename-field'),
                  controller: _nodeNameCtrl,
                  textInputAction: TextInputAction.next,
                  decoration: InputDecoration(
                    isDense: true,
                    labelText: t('节点名称（可选）', 'Node name (opt)'),
                    hintText: t('东京 VPS', 'Tokyo VPS'),
                  ),
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),

          // Auth Mode Toggle
          SizedBox(
            width: double.infinity,
            child: SegmentedButton<WorkSshAuthMode>(
              key: const ValueKey('install-ssh-auth-mode'),
              showSelectedIcon: false,
              segments: [
                ButtonSegment(
                  value: WorkSshAuthMode.privateKey,
                  icon: const Icon(Icons.key_rounded, size: 16),
                  label: Text(t('SSH 密钥', 'SSH Key')),
                ),
                ButtonSegment(
                  value: WorkSshAuthMode.password,
                  icon: const Icon(Icons.password_rounded, size: 16),
                  label: Text(t('密码', 'Password')),
                ),
              ],
              selected: {_authMode},
              onSelectionChanged: (sel) => setState(() {
                _authMode = sel.first;
                _sshError = null;
              }),
            ),
          ),
          const SizedBox(height: 10),

          if (_authMode == WorkSshAuthMode.privateKey) ...[
            TextField(
              key: const ValueKey('install-ssh-key-field'),
              controller: _keyCtrl,
              maxLines: 4,
              minLines: 2,
              autocorrect: false,
              enableSuggestions: false,
              style: const TextStyle(fontFamily: 'monospace', fontSize: 12),
              decoration: InputDecoration(
                isDense: true,
                labelText: t('SSH 私钥（PEM）', 'SSH Private Key (PEM)'),
                hintText: '-----BEGIN OPENSSH PRIVATE KEY-----',
                alignLabelWithHint: true,
              ),
            ),
            const SizedBox(height: 8),
            Wrap(
              spacing: 8,
              runSpacing: 6,
              children: [
                OutlinedButton.icon(
                  key: const ValueKey('install-ssh-import-key-btn'),
                  onPressed: _importKey,
                  icon: const Icon(Icons.upload_file_rounded, size: 16),
                  label: Text(t('从文件导入密钥', 'Import key file')),
                ),
              ],
            ),
            const SizedBox(height: 8),
            TextField(
              key: const ValueKey('install-ssh-passphrase-field'),
              controller: _passphraseCtrl,
              obscureText: _obscurePassphrase,
              autocorrect: false,
              enableSuggestions: false,
              decoration: InputDecoration(
                isDense: true,
                labelText: t('私钥口令（可选）', 'Key passphrase (optional)'),
                suffixIcon: IconButton(
                  tooltip: _obscurePassphrase ? t('显示', 'Show') : t('隐藏', 'Hide'),
                  icon: Icon(_obscurePassphrase ? Icons.visibility_outlined : Icons.visibility_off_outlined, size: 18),
                  onPressed: () => setState(() => _obscurePassphrase = !_obscurePassphrase),
                ),
              ),
            ),
          ] else
            TextField(
              key: const ValueKey('install-ssh-password-field'),
              controller: _passwordCtrl,
              obscureText: _obscurePassword,
              autocorrect: false,
              enableSuggestions: false,
              decoration: InputDecoration(
                isDense: true,
                labelText: t('SSH 登录密码', 'SSH Password'),
                prefixIcon: const Icon(Icons.lock_outline_rounded, size: 18),
                suffixIcon: IconButton(
                  tooltip: _obscurePassword ? t('显示', 'Show') : t('隐藏', 'Hide'),
                  icon: Icon(_obscurePassword ? Icons.visibility_outlined : Icons.visibility_off_outlined, size: 18),
                  onPressed: () => setState(() => _obscurePassword = !_obscurePassword),
                ),
              ),
            ),

          const SizedBox(height: 10),

          // Collapsible shared installation params (feeds both SSH deploy & manual CLI)
          InkWell(
            key: const ValueKey('install-params-toggle'),
            borderRadius: MewRadius.rSm,
            onTap: () => setState(() => _showParams = !_showParams),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 6),
              child: Row(
                children: [
                  Icon(Icons.tune_rounded, size: 16, color: scheme.primary),
                  const SizedBox(width: 6),
                  Expanded(
                    child: Text(
                      t('自定义安装参数（端口 / 域名 / 镜像源 / 隔离）', 'Customize options (Port / Domain / Mirror / Sandbox)'),
                      style: theme.textTheme.labelMedium?.copyWith(color: scheme.primary, fontWeight: FontWeight.w600),
                    ),
                  ),
                  Icon(
                    _showParams ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                    size: 18,
                    color: scheme.onSurfaceVariant,
                  ),
                ],
              ),
            ),
          ),

          _collapsible(
            context,
            child: _showParams
                ? Padding(
                    padding: const EdgeInsets.only(top: 8, bottom: 10),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Row(
                          children: [
                            SizedBox(
                              width: 104,
                              child: TextField(
                                key: const ValueKey('install-port-field'),
                                controller: _portCtrl,
                                keyboardType: TextInputType.number,
                                inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                                decoration: InputDecoration(
                                  isDense: true,
                                  labelText: t('端口', 'Port'),
                                  hintText: '${_agent.defaultPort}',
                                ),
                                onChanged: (raw) => setState(() {
                                  final parsed = int.tryParse(raw.trim());
                                  _portManuallyEdited = parsed != null && parsed != _agent.defaultPort;
                                }),
                              ),
                            ),
                            const SizedBox(width: 8),
                            Expanded(
                              child: TextField(
                                key: const ValueKey('install-domain-field'),
                                controller: _domainCtrl,
                                autocorrect: false,
                                decoration: InputDecoration(
                                  isDense: true,
                                  labelText: t('可选域名', 'Domain (optional)'),
                                  hintText: 'work.example.com',
                                ),
                                onChanged: (_) => setState(() {}),
                              ),
                            ),
                          ],
                        ),
                        if (_portWarning != null) ...[
                          const SizedBox(height: 8),
                          WorkDeployWarningBanner(
                            message: _portWarning!,
                            fixLabel: t('改用 :${_agent.defaultPort}', 'Use :${_agent.defaultPort}'),
                            onFix: () => setState(() {
                              _portManuallyEdited = false;
                              _portCtrl.text = '${_agent.defaultPort}';
                            }),
                          ),
                        ],
                        const SizedBox(height: 10),
                        MewDropdownField<String>(
                          key: const ValueKey('install-mirror-dropdown'),
                          labelText: t('国内镜像源 / 下载加速', 'Download mirror'),
                          leadingIcon: Icons.cloud_download_outlined,
                          value: _mirrorPrefix,
                          options: _mirrorOptions(),
                          onChanged: (value) => setState(() => _mirrorPrefix = value),
                        ),
                        const SizedBox(height: 10),
                        Wrap(
                          spacing: 8,
                          runSpacing: 8,
                          children: [
                            FilterChip(
                              key: const ValueKey('install-docker-toggle'),
                              selected: _withDocker,
                              showCheckmark: true,
                              avatar: _withDocker ? null : const Icon(Icons.shield_outlined, size: 16),
                              label: Text(t('Docker 强隔离', 'Docker isolation')),
                              onSelected: (v) => setState(() => _withDocker = v),
                            ),
                            FilterChip(
                              key: const ValueKey('install-devtools-toggle'),
                              selected: _withDevTools,
                              showCheckmark: true,
                              avatar: _withDevTools ? null : const Icon(Icons.build_circle_outlined, size: 16),
                              label: Text(t('安装常用开发工具链', 'Install dev toolchain')),
                              onSelected: (v) => setState(() => _withDevTools = v),
                            ),
                          ],
                        ),
                      ],
                    ),
                  )
                : const SizedBox.shrink(),
          ),

          if (_sshError != null) ...[
            const SizedBox(height: 4),
            Text(_sshError!, style: theme.textTheme.bodySmall?.copyWith(color: scheme.error)),
            const SizedBox(height: 6),
          ],

          // Primary CTA: Connect & Auto-Deploy via SSH
          SizedBox(
            width: double.infinity,
            child: FilledButton.icon(
              key: const ValueKey('install-ssh-deploy-btn'),
              onPressed: () => unawaited(_launchSshAutoDeploy()),
              icon: const Icon(Icons.rocket_launch_rounded, size: 18),
              label: Text(
                t('部署 ${_agent.displayName} (:$_resolvedPort)', 'Deploy ${_agent.displayName} (:$_resolvedPort)'),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
            ),
          ),
          const SizedBox(height: 6),
          SizedBox(
            width: double.infinity,
            child: TextButton.icon(
              key: const ValueKey('install-open-deploy-center-btn'),
              onPressed: () => Navigator.of(context).pushNamed(
                '/work/deploy',
                arguments: WorkServerDeployArgs(
                  initialAgent: _agent,
                  prefillHost: _hostCtrl.text.trim().isEmpty ? null : _hostCtrl.text.trim(),
                  prefillPort: int.tryParse(_sshPortCtrl.text.trim()),
                  prefillUser: _userCtrl.text.trim().isEmpty ? null : _userCtrl.text.trim(),
                ),
              ),
              icon: const Icon(Icons.open_in_new_rounded, size: 16),
              label: Text(t('打开完整部署中心', 'Open full Deploy Center')),
            ),
          ),

          const SizedBox(height: 10),
          Divider(height: 16, thickness: 0.6, color: mew.subtleBorder),

          // Secondary collapsible section: Manual CLI fallback
          InkWell(
            key: const ValueKey('install-manual-cli-toggle'),
            borderRadius: MewRadius.rSm,
            onTap: () => setState(() => _showManualCli = !_showManualCli),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 6),
              child: Row(
                children: [
                  Icon(Icons.terminal_rounded, size: 16, color: scheme.onSurfaceVariant),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      t('手动复制命令（CLI 备选）', 'Manual Copy Command (CLI Fallback)'),
                      style: theme.textTheme.labelMedium?.copyWith(fontWeight: FontWeight.w600),
                    ),
                  ),
                  Icon(
                    _showManualCli ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                    size: 18,
                    color: scheme.onSurfaceVariant,
                  ),
                ],
              ),
            ),
          ),
          _collapsible(
            context,
            child: _showManualCli
                ? Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Container(
                          width: double.infinity,
                          padding: const EdgeInsets.fromLTRB(14, 12, 14, 12),
                          decoration: BoxDecoration(
                            color: mew.codeSurface,
                            borderRadius: MewRadius.rMd,
                            border: Border.all(color: mew.cardBorder.withValues(alpha: dark ? 0.9 : 0.85), width: 0.85),
                          ),
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Row(
                                children: [
                                  Text(
                                    'bash',
                                    style: theme.textTheme.labelSmall?.copyWith(
                                      color: scheme.onSurfaceVariant,
                                      fontWeight: FontWeight.w600,
                                    ),
                                  ),
                                  const SizedBox(width: 8),
                                  Expanded(
                                    child: Text(
                                      t('支持 Ubuntu / Debian / macOS / WSL2', 'Ubuntu / Debian / macOS / WSL2'),
                                      maxLines: 1,
                                      overflow: TextOverflow.ellipsis,
                                      textAlign: TextAlign.end,
                                      style: theme.textTheme.labelSmall?.copyWith(
                                        color: scheme.onSurfaceVariant.withValues(alpha: 0.8),
                                        fontSize: 10.5,
                                      ),
                                    ),
                                  ),
                                ],
                              ),
                              const SizedBox(height: 8),
                              SingleChildScrollView(
                                scrollDirection: Axis.horizontal,
                                child: SelectableText(
                                  cmd,
                                  key: const ValueKey('install-command-text'),
                                  style: TextStyle(
                                    fontFamily: 'monospace',
                                    fontFamilyFallback: const ['Menlo', 'Courier'],
                                    fontSize: 12.5,
                                    height: 1.45,
                                    color: mew.inlineCode,
                                    fontWeight: FontWeight.w600,
                                  ),
                                ),
                              ),
                            ],
                          ),
                        ),
                        const SizedBox(height: 10),
                        SizedBox(
                          width: double.infinity,
                          child: OutlinedButton.icon(
                            key: const ValueKey('install-copy-btn'),
                            onPressed: () => _copyCommand(cmd, isMainInstall: true),
                            icon: Icon(_copiedCommand ? Icons.check_rounded : Icons.copy_rounded, size: 18),
                            label: Text(
                              _copiedCommand
                                  ? t('已复制安装命令', 'Install command copied')
                                  : t('一键复制安装命令', 'Copy one-line install command'),
                            ),
                          ),
                        ),
                        const SizedBox(height: 10),
                        Wrap(
                          spacing: 8,
                          runSpacing: 8,
                          children: [
                            OutlinedButton.icon(
                              key: const ValueKey('install-link-tutorial'),
                              onPressed: () => openWorkExternalUrl(
                                context,
                                tutorialUrl,
                                errorLabel: t('无法打开部署教程', 'Could not open deployment tutorial'),
                              ),
                              icon: const Icon(Icons.menu_book_outlined, size: 16),
                              label: Text(t('查看部署教程（GitHub Docs）', 'Deployment Docs (GitHub)')),
                            ),
                            OutlinedButton.icon(
                              key: const ValueKey('install-link-repo'),
                              onPressed: () => openWorkExternalUrl(
                                context,
                                repoUrl,
                                errorLabel: t('无法打开 GitHub 仓库', 'Could not open GitHub repository'),
                              ),
                              icon: const Icon(Icons.code_rounded, size: 16),
                              label: Text(t('打开 GitHub 仓库', 'GitHub Repo')),
                            ),
                            OutlinedButton.icon(
                              key: const ValueKey('install-link-releases'),
                              onPressed: () => openWorkExternalUrl(
                                context,
                                releasesUrl,
                                errorLabel: t('无法打开 Releases 页面', 'Could not open Releases page'),
                              ),
                              icon: const Icon(Icons.inventory_2_outlined, size: 16),
                              label: Text(t('查看 Release 拓展包', 'Release WorkPacks')),
                            ),
                          ],
                        ),
                        const SizedBox(height: 8),
                        Divider(height: 16, thickness: 0.6, color: mew.subtleBorder),

                        // Collapsible deployment steps
                        InkWell(
                          key: const ValueKey('install-steps-toggle'),
                          borderRadius: MewRadius.rSm,
                          onTap: () => setState(() => _showGuideSteps = !_showGuideSteps),
                          child: Padding(
                            padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 6),
                            child: Row(
                              children: [
                                Icon(Icons.checklist_rounded, size: 16, color: scheme.onSurfaceVariant),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: Text(
                                    t('5 步快速上手说明', '5-step quick start guide'),
                                    style: theme.textTheme.labelMedium?.copyWith(fontWeight: FontWeight.w600),
                                  ),
                                ),
                                Icon(
                                  _showGuideSteps ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                                  size: 18,
                                  color: scheme.onSurfaceVariant,
                                ),
                              ],
                            ),
                          ),
                        ),
                        _collapsible(
                          context,
                          child: _showGuideSteps
                              ? Padding(
                                  padding: const EdgeInsets.fromLTRB(6, 4, 6, 8),
                                  child: Text(
                                    buildSetupGuideSummary(zh: I18n.isZh, agent: _agent),
                                    style: theme.textTheme.bodySmall?.copyWith(
                                      color: scheme.onSurfaceVariant,
                                      height: 1.55,
                                    ),
                                  ),
                                )
                              : const SizedBox.shrink(),
                        ),

                        // Collapsible mewhubctl management commands cheat sheet
                        InkWell(
                          key: const ValueKey('install-cheatsheet-toggle'),
                          borderRadius: MewRadius.rSm,
                          onTap: () => setState(() => _showCheatSheet = !_showCheatSheet),
                          child: Padding(
                            padding: const EdgeInsets.symmetric(horizontal: 4, vertical: 6),
                            child: Row(
                              children: [
                                Icon(Icons.terminal_outlined, size: 16, color: scheme.onSurfaceVariant),
                                const SizedBox(width: 8),
                                Expanded(
                                  child: Text(
                                    _agent == WorkDeployAgent.codex
                                        ? t('常用管理命令速查（mewhubctl）', 'Management commands cheat sheet (mewhubctl)')
                                        : t(
                                            '常用管理命令速查（mewhubctl --agent ${_agent.wire}）',
                                            'Management commands cheat sheet (mewhubctl --agent ${_agent.wire})',
                                          ),
                                    style: theme.textTheme.labelMedium?.copyWith(fontWeight: FontWeight.w600),
                                  ),
                                ),
                                Icon(
                                  _showCheatSheet ? Icons.expand_less_rounded : Icons.expand_more_rounded,
                                  size: 18,
                                  color: scheme.onSurfaceVariant,
                                ),
                              ],
                            ),
                          ),
                        ),
                        _collapsible(
                          context,
                          child: _showCheatSheet
                              ? Padding(
                                  padding: const EdgeInsets.only(top: 6),
                                  child: Column(
                                    crossAxisAlignment: CrossAxisAlignment.stretch,
                                    children: [
                                      for (final item in _quickCtlCommandsFor(_agent))
                                        Padding(
                                          padding: const EdgeInsets.only(bottom: 6),
                                          child: Container(
                                            padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
                                            decoration: BoxDecoration(
                                              color: mew.codeSurface,
                                              borderRadius: MewRadius.rXs,
                                              border: Border.all(color: mew.subtleBorder, width: 0.75),
                                            ),
                                            child: Row(
                                              children: [
                                                Expanded(
                                                  child: Column(
                                                    crossAxisAlignment: CrossAxisAlignment.start,
                                                    children: [
                                                      Text(
                                                        item.command,
                                                        style: TextStyle(
                                                          fontFamily: 'monospace',
                                                          fontFamilyFallback: const ['Menlo', 'Courier'],
                                                          fontSize: 12.5,
                                                          fontWeight: FontWeight.w700,
                                                          color: scheme.onSurface,
                                                        ),
                                                      ),
                                                      const SizedBox(height: 2),
                                                      Text(
                                                        t(item.labelZh, item.labelEn),
                                                        style: theme.textTheme.labelSmall?.copyWith(
                                                          color: scheme.onSurfaceVariant,
                                                        ),
                                                      ),
                                                    ],
                                                  ),
                                                ),
                                                IconButton(
                                                  tooltip: t('复制命令', 'Copy command'),
                                                  visualDensity: VisualDensity.compact,
                                                  icon: const Icon(Icons.copy_rounded, size: 17),
                                                  onPressed: () => _copyCommand(item.command),
                                                ),
                                              ],
                                            ),
                                          ),
                                        ),
                                      Align(
                                        alignment: Alignment.centerRight,
                                        child: TextButton.icon(
                                          key: const ValueKey('install-copy-cheatsheet-btn'),
                                          onPressed: () =>
                                              _copyCommand(buildManagementCommandsCheatSheet(agent: _agent)),
                                          icon: const Icon(Icons.copy_all_rounded, size: 17),
                                          label: Text(t('复制完整速查表', 'Copy full cheat sheet')),
                                        ),
                                      ),
                                    ],
                                  ),
                                )
                              : const SizedBox.shrink(),
                        ),
                      ],
                    ),
                  )
                : const SizedBox.shrink(),
          ),
        ],
      ),
    );
  }
}
