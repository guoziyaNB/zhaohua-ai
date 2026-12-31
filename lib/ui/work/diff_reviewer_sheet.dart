import 'dart:async';

import 'package:flutter/material.dart';
import 'package:re_highlight/languages/all.dart';
import 'package:re_highlight/re_highlight.dart';
import 'package:re_highlight/styles/atom-one-dark.dart';
import 'package:re_highlight/styles/github.dart';

import '../../core/i18n.dart';
import '../../work/work.dart';
import '../theme.dart';
import '../widgets/common.dart';

final Highlight _diffHighlight = Highlight()..registerLanguages(builtinAllLanguages);

enum DiffViewMode { unified, split }

/// An inline review annotation attached by the user to a specific file & line.
class DiffLineAnnotation {
  const DiffLineAnnotation({
    required this.id,
    required this.path,
    required this.lineNumber,
    required this.lineText,
    required this.comment,
  });

  final String id;
  final String path;
  final int lineNumber;
  final String lineText;
  final String comment;
}

/// Opens the full-screen modal Diff reviewer sheet.
Future<void> showDiffReviewerSheet(
  BuildContext context, {
  required List<WorkDiffFile> files,
  String? initialPath,
  Future<void> Function(String path, int hunkIndex)? onRevertHunk,
  Future<void> Function(String reviewPrompt)? onSendReviewFeedback,
  Future<List<WorkDiffFile>> Function()? onRefresh,
  Future<void> Function(String path)? onDownloadFile,
  VoidCallback? onOpenGitWorkflow,
}) => showModalBottomSheet<void>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  builder: (sheetCtx) => SizedBox(
    height: MediaQuery.sizeOf(sheetCtx).height * 0.92,
    child: Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 12, 8, 4),
          child: Row(
            children: [
              Icon(Icons.difference_outlined, size: 20, color: Theme.of(sheetCtx).colorScheme.primary),
              const SizedBox(width: 8),
              Expanded(
                child: Text(
                  t('代码 Diff 审阅', 'Code Diff Reviewer'),
                  style: Theme.of(sheetCtx).textTheme.titleMedium?.copyWith(fontWeight: FontWeight.w700),
                ),
              ),
              IconButton(
                tooltip: t('关闭', 'Close'),
                onPressed: () => Navigator.of(sheetCtx).pop(),
                icon: const Icon(Icons.close_rounded),
              ),
            ],
          ),
        ),
        const Divider(height: 1),
        Expanded(
          child: DiffReviewerView(
            files: files,
            initialPath: initialPath,
            onRevertHunk: onRevertHunk,
            onRefresh: onRefresh,
            onDownloadFile: onDownloadFile,
            onOpenGitWorkflow: onOpenGitWorkflow == null
                ? null
                : () {
                    Navigator.of(sheetCtx).pop();
                    onOpenGitWorkflow();
                  },
            onSendReviewFeedback: onSendReviewFeedback == null
                ? null
                : (prompt) async {
                    await onSendReviewFeedback(prompt);
                    if (sheetCtx.mounted) Navigator.of(sheetCtx).pop();
                  },
          ),
        ),
      ],
    ),
  ),
);

/// Syntax-highlighted Unified / Split Diff reviewer supporting single-hunk revert
/// and line-level inline review annotations dispatched directly back to Codex.
class DiffReviewerView extends StatefulWidget {
  const DiffReviewerView({
    super.key,
    required this.files,
    this.initialPath,
    this.onRevertHunk,
    this.onSendReviewFeedback,
    this.onRefresh,
    this.onDownloadFile,
    this.onOpenGitWorkflow,
  });

  final List<WorkDiffFile> files;
  final String? initialPath;
  final Future<void> Function(String path, int hunkIndex)? onRevertHunk;
  final Future<void> Function(String reviewPrompt)? onSendReviewFeedback;
  final Future<List<WorkDiffFile>> Function()? onRefresh;
  final Future<void> Function(String path)? onDownloadFile;
  final VoidCallback? onOpenGitWorkflow;

  @override
  State<DiffReviewerView> createState() => _DiffReviewerViewState();
}

class _DiffReviewerViewState extends State<DiffReviewerView> {
  late List<WorkDiffFile> _files = widget.files;
  String? _selectedPath;
  DiffViewMode _mode = DiffViewMode.unified;
  final List<DiffLineAnnotation> _annotations = [];
  bool _refreshing = false;
  bool _sendingFeedback = false;
  bool _downloading = false;

  @override
  void initState() {
    super.initState();
    _selectedPath = widget.initialPath ?? (_files.isNotEmpty ? _files.first.path : null);
  }

  @override
  void didUpdateWidget(DiffReviewerView oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.files != oldWidget.files) {
      _files = widget.files;
      if (_selectedPath == null || !_files.any((f) => f.path == _selectedPath)) {
        _selectedPath = widget.initialPath ?? (_files.isNotEmpty ? _files.first.path : null);
      }
    }
  }

  WorkDiffFile? get _activeFile {
    if (_files.isEmpty) return null;
    for (final f in _files) {
      if (f.path == _selectedPath) return f;
    }
    return _files.first;
  }

  Future<void> _downloadActiveFile(WorkDiffFile file) async {
    final cb = widget.onDownloadFile;
    if (cb == null || _downloading || normalizeWorkDiffStatus(file.status) == 'D') return;
    setState(() => _downloading = true);
    try {
      await cb(file.path);
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _downloading = false);
    }
  }

  Future<void> _refresh() async {
    if (widget.onRefresh == null || _refreshing) return;
    setState(() => _refreshing = true);
    try {
      final latest = await widget.onRefresh!();
      if (mounted) {
        setState(() {
          _files = latest;
          if (_selectedPath == null || !_files.any((f) => f.path == _selectedPath)) {
            _selectedPath = _files.isNotEmpty ? _files.first.path : null;
          }
        });
      }
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    } finally {
      if (mounted) setState(() => _refreshing = false);
    }
  }

  Future<void> _addAnnotation(String path, int lineNumber, String lineText) async {
    FocusManager.instance.primaryFocus?.unfocus();
    final comment = await showDialog<String>(
      context: context,
      builder: (_) => _InlineCommentDialog(path: path, lineNumber: lineNumber),
    );
    if (comment == null || comment.trim().isEmpty || !mounted) return;
    setState(() {
      _annotations.add(
        DiffLineAnnotation(
          id: '${path}_${lineNumber}_${DateTime.now().microsecondsSinceEpoch}',
          path: path,
          lineNumber: lineNumber,
          lineText: lineText,
          comment: comment.trim(),
        ),
      );
    });
  }

  Future<void> _revertHunk(WorkDiffFile file, int hunkIndex) async {
    if (widget.onRevertHunk == null) return;
    final ok = await confirm(
      context,
      t('回滚此代码块？', 'Revert this hunk?'),
      message: t('将撤销 ${file.path} 中第 ${hunkIndex + 1} 处变更。', 'Revert hunk #${hunkIndex + 1} in ${file.path}.'),
      ok: t('回滚', 'Revert'),
      destructive: true,
    );
    if (!ok || !mounted) return;
    try {
      await widget.onRevertHunk!(file.path, hunkIndex);
      if (mounted) {
        toast(context, t('已回滚该代码块', 'Hunk reverted'));
        await _refresh();
      }
    } catch (e) {
      if (mounted) toast(context, '$e', error: true);
    }
  }

  Future<void> _sendAllFeedback() async {
    if (_annotations.isEmpty || widget.onSendReviewFeedback == null || _sendingFeedback) return;
    setState(() => _sendingFeedback = true);
    final buf = StringBuffer()
      ..writeln(t('请根据以下逐行代码审阅批注进行返工修改：', 'Please revise the code based on these inline review comments:'));
    for (var i = 0; i < _annotations.length; i++) {
      final a = _annotations[i];
      buf.writeln('${i + 1}. `${a.path}:${a.lineNumber}`');
      if (a.lineText.trim().isNotEmpty) {
        buf.writeln('   > `${a.lineText.trim()}`');
      }
      buf.writeln('   ${a.comment}');
    }
    try {
      await widget.onSendReviewFeedback!(buf.toString().trim());
      if (mounted) {
        setState(() => _annotations.clear());
        toast(context, t('已将批注发回代理返工', 'Review feedback sent to agent'));
      }
    } finally {
      if (mounted) setState(() => _sendingFeedback = false);
    }
  }

  List<WorkDiffHunk> _resolveHunks(WorkDiffFile file) {
    if (file.hunks.isNotEmpty) return file.hunks;
    if (file.rawDiff.trim().isEmpty) return const [];
    return parseRawUnifiedDiff(file.rawDiff);
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final file = _activeFile;
    final totalAdditions = _files.fold<int>(0, (sum, f) => sum + f.additions);
    final totalDeletions = _files.fold<int>(0, (sum, f) => sum + f.deletions);

    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Container(
          key: const ValueKey('diff-summary-bar'),
          margin: const EdgeInsets.fromLTRB(12, 8, 12, 2),
          padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
          decoration: BoxDecoration(
            color: mew.cardSurface,
            borderRadius: MewRadius.rSm,
            border: Border.all(color: mew.cardBorder.withValues(alpha: 0.9), width: 0.85),
          ),
          child: Wrap(
            spacing: 8,
            runSpacing: 6,
            alignment: WrapAlignment.spaceBetween,
            crossAxisAlignment: WrapCrossAlignment.center,
            children: [
              Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  Text(
                    t('共 ${_files.length} 个修改文件', '${_files.length} files changed'),
                    style: theme.textTheme.labelLarge?.copyWith(
                      fontWeight: FontWeight.w700,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                  const SizedBox(width: 10),
                  Text(
                    t('+$totalAdditions 行', '+$totalAdditions'),
                    style: theme.textTheme.labelMedium?.copyWith(
                      color: mew.success,
                      fontWeight: FontWeight.w800,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                  const SizedBox(width: 8),
                  Text(
                    t('-$totalDeletions 行', '-$totalDeletions'),
                    style: theme.textTheme.labelMedium?.copyWith(
                      color: scheme.error,
                      fontWeight: FontWeight.w800,
                      fontFeatures: const [FontFeature.tabularFigures()],
                    ),
                  ),
                ],
              ),
              if (widget.onOpenGitWorkflow != null)
                FilledButton.tonalIcon(
                  key: const ValueKey('diff-open-git-btn'),
                  style: FilledButton.styleFrom(
                    visualDensity: VisualDensity.compact,
                    shape: const StadiumBorder(),
                    padding: const EdgeInsets.symmetric(horizontal: 11),
                  ),
                  onPressed: widget.onOpenGitWorkflow,
                  icon: const Icon(Icons.commit_rounded, size: 15),
                  label: Text(
                    t('提交 / 推送 (Git)', 'Commit / Push (Git)'),
                    style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w600),
                  ),
                ),
            ],
          ),
        ),
        Padding(
          padding: const EdgeInsets.fromLTRB(12, 6, 12, 6),
          child: Row(
            children: [
              SegmentedButton<DiffViewMode>(
                key: const ValueKey('diff-mode-toggle'),
                style: ButtonStyle(
                  visualDensity: VisualDensity.compact,
                  tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                ),
                segments: [
                  ButtonSegment(
                    value: DiffViewMode.unified,
                    label: Text(t('统一', 'Unified'), style: const TextStyle(fontSize: 12)),
                  ),
                  ButtonSegment(
                    value: DiffViewMode.split,
                    label: Text(t('分栏', 'Split'), style: const TextStyle(fontSize: 12)),
                  ),
                ],
                selected: {_mode},
                onSelectionChanged: (set) => setState(() => _mode = set.first),
              ),
              const Spacer(),
              if (widget.onDownloadFile != null && file != null && normalizeWorkDiffStatus(file.status) != 'D')
                IconButton(
                  key: ValueKey('diff-download-${file.path}'),
                  tooltip: t('下载当前文件', 'Download file'),
                  visualDensity: VisualDensity.compact,
                  onPressed: _downloading ? null : () => unawaited(_downloadActiveFile(file)),
                  icon: _downloading
                      ? const SizedBox(width: 15, height: 15, child: CircularProgressIndicator(strokeWidth: 2))
                      : const Icon(Icons.download_rounded, size: 19),
                ),
              if (widget.onRefresh != null)
                IconButton(
                  tooltip: t('刷新 Diff', 'Refresh diff'),
                  visualDensity: VisualDensity.compact,
                  onPressed: _refreshing ? null : _refresh,
                  icon: _refreshing
                      ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                      : const Icon(Icons.refresh_rounded, size: 19),
                ),
            ],
          ),
        ),
        if (_files.isNotEmpty)
          SizedBox(
            height: 38,
            child: ListView.separated(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(horizontal: 12),
              itemCount: _files.length,
              separatorBuilder: (_, _) => const SizedBox(width: 6),
              itemBuilder: (context, index) {
                final f = _files[index];
                final selected = f.path == file?.path;
                final baseName = f.path.split('/').last;
                return ChoiceChip(
                  key: ValueKey('diff-file-chip-${f.path}'),
                  selected: selected,
                  visualDensity: VisualDensity.compact,
                  label: Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(baseName, style: const TextStyle(fontSize: 12)),
                      const SizedBox(width: 5),
                      Container(
                        padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                        decoration: BoxDecoration(
                          color: mew.success.withValues(alpha: 0.12),
                          borderRadius: MewRadius.rPill,
                        ),
                        child: Text(
                          '+${f.additions}',
                          style: TextStyle(
                            fontSize: 10.5,
                            color: mew.success,
                            fontWeight: FontWeight.w700,
                            fontFeatures: const [FontFeature.tabularFigures()],
                          ),
                        ),
                      ),
                      const SizedBox(width: 3),
                      Container(
                        padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1),
                        decoration: BoxDecoration(
                          color: scheme.error.withValues(alpha: 0.12),
                          borderRadius: MewRadius.rPill,
                        ),
                        child: Text(
                          '-${f.deletions}',
                          style: TextStyle(
                            fontSize: 10.5,
                            color: scheme.error,
                            fontWeight: FontWeight.w700,
                            fontFeatures: const [FontFeature.tabularFigures()],
                          ),
                        ),
                      ),
                    ],
                  ),
                  onSelected: (_) => setState(() => _selectedPath = f.path),
                );
              },
            ),
          ),
        const SizedBox(height: 6),
        Expanded(
          child: file == null
              ? EmptyState(
                  icon: Icons.difference_outlined,
                  title: t('暂无项目变更', 'No project changes'),
                  subtitle: t(
                    '当远端代理修改代码后，这里会实时展示语法高亮 Diff，并支持点击代码行批注返工。',
                    'Code diffs appear here as the agent edits files.',
                  ),
                )
              : _buildFileDiff(context, file),
        ),
        if (_annotations.isNotEmpty)
          Container(
            key: const ValueKey('diff-review-bar'),
            padding: const EdgeInsets.fromLTRB(14, 10, 14, 10),
            decoration: BoxDecoration(
              color: mew.elevatedSurface,
              border: Border(top: BorderSide(color: mew.cardBorder)),
              boxShadow: MewShadows.soft(context),
            ),
            child: SafeArea(
              top: false,
              child: Row(
                children: [
                  MewPillBadge(
                    label: t('${_annotations.length} 条批注', '${_annotations.length} comments'),
                    icon: Icons.rate_review_outlined,
                    color: scheme.primary,
                  ),
                  const Spacer(),
                  TextButton(onPressed: () => setState(() => _annotations.clear()), child: Text(t('清空', 'Clear'))),
                  const SizedBox(width: 6),
                  FilledButton.icon(
                    key: const ValueKey('diff-send-review'),
                    onPressed: _sendingFeedback || widget.onSendReviewFeedback == null ? null : _sendAllFeedback,
                    icon: const Icon(Icons.send_rounded, size: 16),
                    label: Text(t('发回代理返工', 'Send to Agent')),
                  ),
                ],
              ),
            ),
          ),
      ],
    );
  }

  Widget _buildFileDiff(BuildContext context, WorkDiffFile file) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    final mew = MewThemeColors.of(context);
    final dark = theme.brightness == Brightness.dark;

    if (file.binary) {
      final canDownload = widget.onDownloadFile != null && normalizeWorkDiffStatus(file.status) != 'D';
      return Center(
        child: Padding(
          padding: const EdgeInsets.all(24),
          child: Container(
            padding: const EdgeInsets.all(20),
            constraints: const BoxConstraints(maxWidth: 360),
            decoration: BoxDecoration(
              color: mew.cardSurface,
              borderRadius: MewRadius.rLg,
              border: Border.all(color: mew.cardBorder, width: 0.9),
            ),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                Icon(Icons.insert_drive_file_outlined, size: 28, color: scheme.primary),
                const SizedBox(height: 10),
                Text(
                  t('二进制文件变更（${file.path}）', 'Binary file changed (${file.path})'),
                  textAlign: TextAlign.center,
                  style: theme.textTheme.bodyMedium?.copyWith(color: scheme.onSurfaceVariant),
                ),
                if (canDownload) ...[
                  const SizedBox(height: 14),
                  FilledButton.icon(
                    onPressed: _downloading ? null : () => unawaited(_downloadActiveFile(file)),
                    icon: _downloading
                        ? SizedBox(
                            width: 15,
                            height: 15,
                            child: CircularProgressIndicator(strokeWidth: 2, color: scheme.onPrimary),
                          )
                        : const Icon(Icons.download_rounded, size: 17),
                    label: Text(t('下载文件', 'Download file')),
                  ),
                ],
              ],
            ),
          ),
        ),
      );
    }

    final hunks = _resolveHunks(file);
    final lang = _languageForPath(file.path);

    if (hunks.isEmpty) {
      return Center(
        child: Text(
          t('该文件暂无可展示的代码块', 'No diff hunks available for this file'),
          style: theme.textTheme.bodyMedium?.copyWith(color: scheme.onSurfaceVariant),
        ),
      );
    }

    return ListView.builder(
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 18),
      itemCount: hunks.length,
      itemBuilder: (context, hunkIdx) {
        final hunk = hunks[hunkIdx];
        final rows = _buildDiffRows(hunk);
        return Container(
          key: ValueKey('diff-hunk-${file.path}-$hunkIdx'),
          margin: const EdgeInsets.only(bottom: 12),
          decoration: BoxDecoration(
            color: mew.codeSurface,
            borderRadius: MewRadius.rSm,
            border: Border.all(color: mew.cardBorder.withValues(alpha: 0.9), width: 0.85),
          ),
          clipBehavior: Clip.antiAlias,
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Container(
                padding: const EdgeInsets.fromLTRB(10, 6, 8, 6),
                color: scheme.primary.withValues(alpha: dark ? 0.14 : 0.08),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        hunk.header.isNotEmpty
                            ? hunk.header
                            : '@@ -${hunk.oldStart},${hunk.oldLines} +${hunk.newStart},${hunk.newLines} @@',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontFamily: 'monospace',
                          fontFamilyFallback: const ['Menlo', 'Courier'],
                          fontSize: 11.5,
                          color: scheme.primary,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ),
                    if (widget.onRevertHunk != null)
                      TextButton.icon(
                        key: ValueKey('diff-revert-hunk-$hunkIdx'),
                        style: TextButton.styleFrom(
                          visualDensity: VisualDensity.compact,
                          foregroundColor: scheme.error,
                          padding: const EdgeInsets.symmetric(horizontal: 8),
                        ),
                        onPressed: () => _revertHunk(file, hunkIdx),
                        icon: const Icon(Icons.undo_rounded, size: 15),
                        label: Text(t('回滚块', 'Revert'), style: const TextStyle(fontSize: 11.5)),
                      ),
                  ],
                ),
              ),
              if (_mode == DiffViewMode.unified)
                _buildUnifiedLines(context, file, rows, lang, dark)
              else
                _buildSplitLines(context, file, rows, lang, dark),
            ],
          ),
        );
      },
    );
  }

  Widget _buildUnifiedLines(BuildContext context, WorkDiffFile file, List<_DiffRow> rows, String? lang, bool dark) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final baseStyle = TextStyle(
      fontFamily: 'monospace',
      fontFamilyFallback: const ['Menlo', 'Courier'],
      fontSize: 12,
      height: 1.48,
      color: scheme.onSurface,
    );

    return LayoutBuilder(
      builder: (context, constraints) => SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: ConstrainedBox(
          constraints: BoxConstraints(minWidth: constraints.maxWidth.isFinite ? constraints.maxWidth : 0),
          child: IntrinsicWidth(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                for (var i = 0; i < rows.length; i++) ...[
                  () {
                    final r = rows[i];
                    final lineNo = r.newLine ?? r.oldLine ?? (i + 1);
                    final bg = switch (r.kind) {
                      _DiffLineKind.added => mew.success.withValues(alpha: dark ? 0.19 : 0.13),
                      _DiffLineKind.removed => scheme.error.withValues(alpha: dark ? 0.20 : 0.12),
                      _DiffLineKind.context => Colors.transparent,
                    };
                    final prefixColor = switch (r.kind) {
                      _DiffLineKind.added => mew.success,
                      _DiffLineKind.removed => scheme.error,
                      _DiffLineKind.context => scheme.onSurfaceVariant.withValues(alpha: 0.5),
                    };
                    final lineComments = _annotations
                        .where((a) => a.path == file.path && a.lineNumber == lineNo)
                        .toList();
                    return Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        InkWell(
                          key: ValueKey('diff-line-${file.path}-$lineNo-$i'),
                          onTap: () => _addAnnotation(file.path, lineNo, r.code),
                          child: Container(
                            color: bg,
                            padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 1.5),
                            child: Row(
                              children: [
                                SizedBox(
                                  width: 32,
                                  child: Text(
                                    r.oldLine?.toString() ?? '',
                                    textAlign: TextAlign.right,
                                    style: baseStyle.copyWith(
                                      fontSize: 10.5,
                                      color: scheme.onSurfaceVariant.withValues(alpha: 0.55),
                                    ),
                                  ),
                                ),
                                const SizedBox(width: 6),
                                SizedBox(
                                  width: 32,
                                  child: Text(
                                    r.newLine?.toString() ?? '',
                                    textAlign: TextAlign.right,
                                    style: baseStyle.copyWith(
                                      fontSize: 10.5,
                                      color: scheme.onSurfaceVariant.withValues(alpha: 0.55),
                                    ),
                                  ),
                                ),
                                const SizedBox(width: 6),
                                Text(
                                  r.prefix,
                                  style: baseStyle.copyWith(color: prefixColor, fontWeight: FontWeight.w800),
                                ),
                                const SizedBox(width: 4),
                                Text.rich(_highlightCode(r.code, lang, baseStyle, dark)),
                              ],
                            ),
                          ),
                        ),
                        for (final ann in lineComments)
                          Container(
                            margin: const EdgeInsets.fromLTRB(12, 3, 12, 4),
                            padding: const EdgeInsets.fromLTRB(10, 6, 6, 6),
                            decoration: BoxDecoration(
                              color: scheme.primaryContainer.withValues(alpha: 0.72),
                              borderRadius: MewRadius.rXs,
                              border: Border.all(color: scheme.primary.withValues(alpha: 0.35)),
                            ),
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Icon(Icons.comment_outlined, size: 14, color: scheme.primary),
                                const SizedBox(width: 6),
                                Flexible(
                                  child: Text(
                                    ann.comment,
                                    style: Theme.of(context).textTheme.bodySmall?.copyWith(fontWeight: FontWeight.w600),
                                  ),
                                ),
                                IconButton(
                                  visualDensity: VisualDensity.compact,
                                  iconSize: 14,
                                  onPressed: () => setState(() => _annotations.removeWhere((x) => x.id == ann.id)),
                                  icon: const Icon(Icons.close_rounded),
                                ),
                              ],
                            ),
                          ),
                      ],
                    );
                  }(),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _buildSplitLines(BuildContext context, WorkDiffFile file, List<_DiffRow> rows, String? lang, bool dark) {
    final scheme = Theme.of(context).colorScheme;
    final mew = MewThemeColors.of(context);
    final baseStyle = TextStyle(
      fontFamily: 'monospace',
      fontFamilyFallback: const ['Menlo', 'Courier'],
      fontSize: 11.5,
      height: 1.45,
      color: scheme.onSurface,
    );

    final pairs = <(_DiffRow?, _DiffRow?)>[];
    var i = 0;
    while (i < rows.length) {
      final cur = rows[i];
      if (cur.kind == _DiffLineKind.context) {
        pairs.add((cur, cur));
        i++;
      } else if (cur.kind == _DiffLineKind.removed) {
        final removed = <_DiffRow>[];
        while (i < rows.length && rows[i].kind == _DiffLineKind.removed) {
          removed.add(rows[i++]);
        }
        final added = <_DiffRow>[];
        while (i < rows.length && rows[i].kind == _DiffLineKind.added) {
          added.add(rows[i++]);
        }
        final len = removed.length > added.length ? removed.length : added.length;
        for (var j = 0; j < len; j++) {
          pairs.add((j < removed.length ? removed[j] : null, j < added.length ? added[j] : null));
        }
      } else {
        pairs.add((null, cur));
        i++;
      }
    }

    Widget cell(_DiffRow? row, bool rightSide) {
      if (row == null) {
        return ColoredBox(color: scheme.onSurface.withValues(alpha: 0.03), child: const SizedBox(height: 20));
      }
      final bg = switch (row.kind) {
        _DiffLineKind.added => mew.success.withValues(alpha: dark ? 0.19 : 0.13),
        _DiffLineKind.removed => scheme.error.withValues(alpha: dark ? 0.20 : 0.12),
        _DiffLineKind.context => Colors.transparent,
      };
      final lineNo = rightSide ? (row.newLine ?? row.oldLine ?? 1) : (row.oldLine ?? row.newLine ?? 1);
      return InkWell(
        onTap: () => _addAnnotation(file.path, lineNo, row.code),
        child: Container(
          color: bg,
          padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1.5),
          child: Row(
            children: [
              SizedBox(
                width: 28,
                child: Text(
                  '$lineNo',
                  textAlign: TextAlign.right,
                  style: baseStyle.copyWith(fontSize: 10, color: scheme.onSurfaceVariant.withValues(alpha: 0.55)),
                ),
              ),
              const SizedBox(width: 6),
              Expanded(
                child: Text.rich(
                  _highlightCode(row.code, lang, baseStyle, dark),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                ),
              ),
            ],
          ),
        ),
      );
    }

    return Column(
      children: [
        for (final (left, right) in pairs)
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Expanded(child: cell(left, false)),
              Container(width: 1, height: 20, color: mew.cardBorder.withValues(alpha: 0.7)),
              Expanded(child: cell(right, true)),
            ],
          ),
      ],
    );
  }
}

enum _DiffLineKind { context, added, removed }

class _DiffRow {
  const _DiffRow({required this.kind, required this.prefix, required this.code, this.oldLine, this.newLine});

  final _DiffLineKind kind;
  final String prefix;
  final String code;
  final int? oldLine;
  final int? newLine;
}

List<_DiffRow> _buildDiffRows(WorkDiffHunk hunk) {
  final sourceLines = hunk.lines.isNotEmpty
      ? hunk.lines
      : hunk.raw.split('\n').where((l) => !l.startsWith('@@')).toList();
  var oldNo = hunk.oldStart > 0 ? hunk.oldStart : 1;
  var newNo = hunk.newStart > 0 ? hunk.newStart : 1;
  final out = <_DiffRow>[];
  for (final raw in sourceLines) {
    if (raw.startsWith('+') && !raw.startsWith('+++')) {
      out.add(_DiffRow(kind: _DiffLineKind.added, prefix: '+', code: raw.substring(1), newLine: newNo++));
    } else if (raw.startsWith('-') && !raw.startsWith('---')) {
      out.add(_DiffRow(kind: _DiffLineKind.removed, prefix: '-', code: raw.substring(1), oldLine: oldNo++));
    } else {
      final text = raw.startsWith(' ') ? raw.substring(1) : raw;
      out.add(_DiffRow(kind: _DiffLineKind.context, prefix: ' ', code: text, oldLine: oldNo++, newLine: newNo++));
    }
  }
  return out;
}

/// Parses a raw unified git diff string into structured [WorkDiffHunk]s when the
/// backend only provides `rawDiff`.
List<WorkDiffHunk> parseRawUnifiedDiff(String rawDiff) {
  final hunks = <WorkDiffHunk>[];
  final headerRe = RegExp(r'^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@');
  String? currentHeader;
  var oldStart = 1;
  var oldLines = 0;
  var newStart = 1;
  var newLines = 0;
  var currentLines = <String>[];

  void flush() {
    if (currentHeader == null && currentLines.isEmpty) return;
    hunks.add(
      WorkDiffHunk(
        id: 'hunk-${hunks.length}',
        header: currentHeader ?? '@@ -$oldStart,$oldLines +$newStart,$newLines @@',
        oldStart: oldStart,
        oldLines: oldLines,
        newStart: newStart,
        newLines: newLines,
        lines: List<String>.unmodifiable(currentLines),
        raw: currentLines.join('\n'),
      ),
    );
  }

  for (final line in rawDiff.split('\n')) {
    if (line.startsWith('diff --git') ||
        line.startsWith('index ') ||
        line.startsWith('--- ') ||
        line.startsWith('+++ ')) {
      continue;
    }
    final match = headerRe.firstMatch(line);
    if (match != null) {
      flush();
      currentHeader = line;
      oldStart = int.tryParse(match.group(1) ?? '1') ?? 1;
      oldLines = int.tryParse(match.group(2) ?? '1') ?? 1;
      newStart = int.tryParse(match.group(3) ?? '1') ?? 1;
      newLines = int.tryParse(match.group(4) ?? '1') ?? 1;
      currentLines = <String>[];
    } else if (currentHeader != null || line.startsWith('+') || line.startsWith('-') || line.startsWith(' ')) {
      currentLines.add(line);
    }
  }
  flush();
  return hunks;
}

TextSpan _highlightCode(String code, String? language, TextStyle base, bool dark) {
  if (language == null || code.isEmpty || code.length > 4000) {
    return TextSpan(text: code, style: base);
  }
  try {
    final result = _diffHighlight.highlight(code: code, language: language);
    final renderer = TextSpanRenderer(base, dark ? atomOneDarkTheme : githubTheme);
    result.render(renderer);
    return renderer.span ?? TextSpan(text: code, style: base);
  } catch (_) {
    return TextSpan(text: code, style: base);
  }
}

String? _languageForPath(String path) {
  final dot = path.lastIndexOf('.');
  if (dot < 0 || dot == path.length - 1) return null;
  final ext = path.substring(dot + 1).toLowerCase();
  const extMap = <String, String>{
    'dart': 'dart',
    'go': 'go',
    'js': 'javascript',
    'jsx': 'javascript',
    'ts': 'typescript',
    'tsx': 'typescript',
    'py': 'python',
    'rs': 'rust',
    'kt': 'kotlin',
    'swift': 'swift',
    'java': 'java',
    'c': 'c',
    'h': 'c',
    'cpp': 'cpp',
    'cc': 'cpp',
    'cs': 'csharp',
    'rb': 'ruby',
    'php': 'php',
    'sh': 'bash',
    'bash': 'bash',
    'zsh': 'bash',
    'json': 'json',
    'yaml': 'yaml',
    'yml': 'yaml',
    'toml': 'ini',
    'md': 'markdown',
    'html': 'xml',
    'xml': 'xml',
    'css': 'css',
    'scss': 'scss',
    'sql': 'sql',
    'dockerfile': 'dockerfile',
  };
  final name = extMap[ext] ?? ext;
  return builtinAllLanguages.containsKey(name) ? name : null;
}

class _InlineCommentDialog extends StatefulWidget {
  const _InlineCommentDialog({required this.path, required this.lineNumber});

  final String path;
  final int lineNumber;

  @override
  State<_InlineCommentDialog> createState() => _InlineCommentDialogState();
}

class _InlineCommentDialogState extends State<_InlineCommentDialog> {
  final _ctrl = TextEditingController();

  @override
  void dispose() {
    _ctrl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(
      t('添加行内批注 · ${widget.path}:${widget.lineNumber}', 'Inline comment · ${widget.path}:${widget.lineNumber}'),
    ),
    content: TextField(
      key: const ValueKey('diff-inline-comment-input'),
      controller: _ctrl,
      autofocus: false,
      maxLines: 4,
      minLines: 1,
      decoration: InputDecoration(hintText: t('输入修改建议，完成后可一键发回代理返工…', 'Write review feedback for this line…')),
    ),
    actions: [
      TextButton(onPressed: () => Navigator.pop(context), child: Text(t('取消', 'Cancel'))),
      FilledButton(onPressed: () => Navigator.pop(context, _ctrl.text), child: Text(t('添加批注', 'Add comment'))),
    ],
  );
}
