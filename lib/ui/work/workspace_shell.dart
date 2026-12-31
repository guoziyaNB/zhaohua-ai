import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:provider/provider.dart';

import '../../state/app_state.dart';
import '../../work/work.dart';
import '../chat/chat_page.dart';
import '../widgets/desktop_layout.dart';
import 'work_page.dart';

/// Safely watches [WorkAppState] if provided in the widget tree.
///
/// Returns `null` in isolated widget tests that mount [ChatPage], [ChatDrawer],
/// or [MewHubApp] without injecting [WorkAppState].
WorkAppState? maybeWatchWorkState(BuildContext context) {
  try {
    return Provider.of<WorkAppState>(context, listen: true);
  } on ProviderNotFoundException {
    return null;
  }
}

/// Safely reads [WorkAppState] without subscribing, returning `null` if absent.
WorkAppState? maybeReadWorkState(BuildContext context) {
  try {
    return Provider.of<WorkAppState>(context, listen: false);
  } on ProviderNotFoundException {
    return null;
  }
}

AppState? _maybeReadAppState(BuildContext context) {
  try {
    return Provider.of<AppState>(context, listen: false);
  } on ProviderNotFoundException {
    return null;
  }
}

/// Top-level dual-mode workspace host preserving both [ChatPage] and [WorkPage]
/// simultaneously inside an [IndexedStack] so switching between Chat and Work
/// never drops input drafts, scroll positions, or live streams.
class WorkspaceShell extends StatefulWidget {
  const WorkspaceShell({super.key});

  @override
  State<WorkspaceShell> createState() => _WorkspaceShellState();
}

class _WorkspaceShellState extends State<WorkspaceShell> {
  AppWorkspaceMode? _lastMode;

  void _triggerNewItem(WorkAppState? work, bool isWork) {
    FocusManager.instance.primaryFocus?.unfocus();
    if (isWork && work != null) {
      final node = work.activeNode;
      if (node != null) {
        unawaited(work.createOrReuseEmptySession(nodeId: node.id));
      } else {
        unawaited(Navigator.of(context).pushNamed('/work/pair'));
      }
      return;
    }
    _maybeReadAppState(context)?.newChat();
  }

  Widget _wrapShortcuts(Widget child, {WorkAppState? work, required bool isWork}) {
    final useMeta = MewDesktop.isMacOS;
    return CallbackShortcuts(
      bindings: <ShortcutActivator, VoidCallback>{
        if (work != null)
          SingleActivator(LogicalKeyboardKey.keyW, meta: useMeta, control: !useMeta, shift: true): () {
            FocusManager.instance.primaryFocus?.unfocus();
            work.setMode(isWork ? AppWorkspaceMode.chat : AppWorkspaceMode.work);
          },
        SingleActivator(LogicalKeyboardKey.keyN, meta: useMeta, control: !useMeta): () => _triggerNewItem(work, isWork),
        SingleActivator(LogicalKeyboardKey.comma, meta: useMeta, control: !useMeta): () {
          FocusManager.instance.primaryFocus?.unfocus();
          unawaited(Navigator.of(context).pushNamed('/settings'));
        },
      },
      child: child,
    );
  }

  @override
  Widget build(BuildContext context) {
    final work = maybeWatchWorkState(context);
    if (work == null) {
      return _wrapShortcuts(const ChatPage(key: ValueKey('chat')), isWork: false);
    }

    final mode = work.mode;
    if (_lastMode != null && _lastMode != mode) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        FocusManager.instance.primaryFocus?.unfocus();
      });
    }
    _lastMode = mode;

    final isWork = mode == AppWorkspaceMode.work;
    return _wrapShortcuts(
      IndexedStack(
        key: const ValueKey('workspace-shell-stack'),
        index: isWork ? 1 : 0,
        children: [
          RepaintBoundary(
            child: TickerMode(
              enabled: !isWork,
              child: ExcludeFocus(
                excluding: isWork,
                child: const ChatPage(key: ValueKey('chat-stage')),
              ),
            ),
          ),
          RepaintBoundary(
            child: TickerMode(
              enabled: isWork,
              child: ExcludeFocus(
                excluding: !isWork,
                child: const WorkPage(key: ValueKey('work-stage')),
              ),
            ),
          ),
        ],
      ),
      work: work,
      isWork: isWork,
    );
  }
}
