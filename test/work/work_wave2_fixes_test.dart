import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ai/provider_config.dart';
import 'package:mewhub/data/settings.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:mewhub/ui/work/approval_dock.dart';
import 'package:mewhub/work/work_crypto.dart';
import 'package:mewhub/work/work_event_reducer.dart';
import 'package:mewhub/work/work_models.dart';
import 'package:mewhub/work/work_session_controller.dart';
import 'package:mewhub/work/work_sync_service.dart';

WorkEvent _ev(int seq, String type, Map<String, dynamic> payload, {String? turnId, String? itemId, int tsMs = 1000}) =>
    WorkEvent(
      sessionId: 's1',
      seq: seq,
      eventId: 'e-$seq',
      tsMs: tsMs,
      type: type,
      turnId: turnId,
      itemId: itemId,
      payload: payload,
    );

void main() {
  group('Model parsing & normalization fixes', () {
    test('WorkDiffFile normalizes status aliases', () {
      expect(WorkDiffFile.fromJson({'path': 'a', 'status': 'added'}).status, 'A');
      expect(WorkDiffFile.fromJson({'path': 'b', 'status': 'create'}).status, 'A');
      expect(WorkDiffFile.fromJson({'path': 'c', 'status': 'deleted'}).status, 'D');
      expect(WorkDiffFile.fromJson({'path': 'd', 'status': 'remove'}).status, 'D');
      expect(WorkDiffFile.fromJson({'path': 'e', 'status': 'renamed'}).status, 'R');
      expect(WorkDiffFile.fromJson({'path': 'f', 'status': 'modified'}).status, 'M');
      expect(WorkDiffFile.fromJson({'path': 'g', 'status': 'unknown'}).status, 'M');
    });

    test('WorkFileEntry normalizes Unix seconds and milliseconds', () {
      final sec = WorkFileEntry.fromJson({'path': 'a.dart', 'mod_time': 1700000000});
      final ms = WorkFileEntry.fromJson({'path': 'b.dart', 'modified_at_ms': 1700000000123});
      expect(sec.modifiedAtMs, 1700000000000);
      expect(ms.modifiedAtMs, 1700000000123);
    });

    test('WorkGitStatus preserves is_git_repo and deduplicates MM files in totalChanges', () {
      final nonGit = WorkGitStatus.fromJson({'is_git_repo': false});
      expect(nonGit.isGitRepo, isFalse);

      final repo = WorkGitStatus.fromJson({
        'branch': 'main',
        'staged': ['lib/a.dart'],
        'unstaged': ['lib/a.dart', 'lib/b.dart'],
        'untracked': ['lib/c.dart'],
      });
      expect(repo.isGitRepo, isTrue);
      expect(repo.totalChanges, 3);
    });

    test('WorkSession preserves worktree_path through JSON roundtrip', () {
      final s = WorkSession.fromJson({
        'id': 'ses-wt',
        'node_id': 'n1',
        'workspace_id': 'ws-1',
        'worktree_path': '/tmp/worktree-1',
        'git_branch': 'feat/wt',
      });
      expect(s.worktreePath, '/tmp/worktree-1');
      expect(s.toJson()['worktreePath'], '/tmp/worktree-1');
      expect(s.copyWith(gitBranch: 'main').worktreePath, '/tmp/worktree-1');
    });

    test('WorkToolCall.isError covers explicit flag and terminal failure statuses', () {
      expect(
        const WorkToolCall(callId: '1', kind: 'mcp', title: 't', startedAtMs: 0, seq: 1, isError: true).isError,
        isTrue,
      );
      for (final st in ['failed', 'error', 'denied', 'declined', 'cancelled', 'canceled']) {
        expect(
          WorkToolCall(callId: '1', kind: 'shell', title: 't', status: st, startedAtMs: 0, seq: 1).isError,
          isTrue,
        );
      }
      expect(
        const WorkToolCall(callId: '1', kind: 'shell', title: 't', status: 'completed', startedAtMs: 0, seq: 1).isError,
        isFalse,
      );
    });

    test('WorkUserInputQuestion parses multiSelect and WorkApprovalRequest parses resolved_by', () {
      final q = WorkUserInputQuestion.fromJson({'id': 'q1', 'question': 'Pick', 'multi_select': true});
      expect(q.multiSelect, isTrue);

      final ap = WorkApprovalRequest.fromJson({
        'approval_id': 'a1',
        'resolved': true,
        'decision': 'allow_once',
        'resolved_by': 'phone-1',
      }, sessionId: 's1');
      expect(ap.resolvedByDevice, 'phone-1');
    });

    test('canonicalWorkModelRef matches bare model.modelId', () {
      final settings = AppSettings.initial().copyWith(
        providers: [
          ProviderConfig(
            id: 'prov-1',
            kind: ProviderKind.openai,
            name: 'OpenAI',
            baseUrl: 'https://api.openai.com/v1',
            models: [ModelConfig(id: 'local-uuid', modelId: 'gpt-5-codex')],
          ),
        ],
      );
      expect(canonicalWorkModelRef(settings, 'gpt-5-codex'), 'prov-1/gpt-5-codex');
    });

    test('resolveEffectiveWorkModelRef does not leak unallowed local providers when scoped', () {
      final settings = AppSettings.initial().copyWith(
        providers: [
          ProviderConfig(
            id: 'prov-blocked',
            kind: ProviderKind.openai,
            name: 'Blocked',
            baseUrl: 'https://api.openai.com/v1',
            models: [ModelConfig(id: 'm-blocked', modelId: 'gpt-blocked')],
          ),
        ],
        chatModelId: 'm-blocked',
      );
      expect(resolveEffectiveWorkModelRef(settings, allowedProviderIds: {'prov-other'}), '');
    });
  });

  group('WorkEventReducer fixes', () {
    test('handles plan alias, images alias, waitingInput interruption, and orphaned approval expiration', () {
      final state = WorkEventReducer.reduce([
        _ev(1, 'session.snapshot_reset', {
          'plan': [
            {'title': 'Init', 'status': 'completed'},
          ],
        }),
        _ev(2, 'turn.started', {
          'prompt': 'Inspect image',
          'images': ['/tmp/a.png'],
        }, turnId: 't1'),
        _ev(3, 'approval.requested', {
          'approval_id': 'ap-q1',
          'kind': 'user_input',
          'title': 'Need choice',
          'questions': [
            {'id': 'q1', 'question': 'Go?'},
          ],
        }, turnId: 't1'),
        _ev(4, 'turn.interrupted', {'reason': 'User stopped'}, turnId: 't1'),
      ]);

      expect(state.planSteps.single.title, 'Init');
      final prompt = state.entries.whereType<UserPromptEntry>().single;
      expect(prompt.attachments, ['/tmp/a.png']);
      expect(state.sessionState, WorkSessionState.idle);
      expect(state.pendingApprovals, isEmpty);
      final approvalEntry = state.entries.whereType<ApprovalEntry>().single;
      expect(approvalEntry.request.resolved, isTrue);
      expect(approvalEntry.request.resolvedNote, 'Turn interrupted');
    });

    test('upserts duplicate tool.started, dedupes identical stderr/output, and ignores single-file diff totals', () {
      final state = WorkEventReducer.reduce([
        _ev(1, 'tool.started', {'call_id': 'c1', 'kind': 'shell', 'title': 'Run'}, turnId: 't1'),
        _ev(2, 'tool.started', {'call_id': 'c1', 'kind': 'shell', 'title': 'Run tests'}, turnId: 't1'),
        _ev(3, 'tool.output_delta', {'call_id': 'c1', 'stream': 'stderr', 'delta': 'boom\n'}, turnId: 't1'),
        _ev(4, 'tool.completed', {
          'call_id': 'c1',
          'status': 'completed',
          'is_error': true,
          'output': 'boom\n',
        }, turnId: 't1'),
        _ev(5, 'tool.started', {'call_id': 'c2', 'kind': 'web_search', 'title': 'Search'}, turnId: 't1'),
        _ev(6, 'tool.started', {'call_id': 'c3', 'kind': 'glob', 'title': 'Glob'}, turnId: 't1'),
        _ev(7, 'file.diff_updated', {'path': 'a.dart', 'additions': 5, 'deletions': 2}),
        _ev(8, 'file.diff_updated', {'path': 'b.dart', 'additions': 3, 'deletions': 1}),
      ]);

      final toolEntries = state.entries.whereType<ToolCallEntry>().toList();
      expect(toolEntries.length, 1);
      expect(toolEntries.single.call.title, 'Run tests');
      expect(toolEntries.single.call.isError, isTrue);
      expect(toolEntries.single.call.status, 'failed');
      expect(toolEntries.single.call.output, isEmpty);
      expect(toolEntries.single.call.stderr, 'boom\n');

      final explore = state.entries.whereType<ExplorationGroupEntry>().single;
      expect(explore.group.calls.length, 2);

      expect(state.totalFilesChanged, 2);
      expect(state.totalAdditions, 8);
      expect(state.totalDeletions, 3);
    });
  });

  group('WorkSyncService scoping, HLC padding, and canonical hash', () {
    test('keeps model secret headers scoped per model and zero-pads HLC', () {
      final settings = AppSettings.initial().copyWith(
        providers: [
          ProviderConfig(
            id: 'p1',
            kind: ProviderKind.openai,
            name: 'GW',
            apiKey: 'sk-main',
            baseUrl: 'https://api.example.com/v1',
            headers: const [KeyValue('X-Provider-Secret', 'prov-sec')],
            models: [
              ModelConfig(id: 'm1', modelId: 'model-a', headers: const [KeyValue('X-Model-Token', 'tok-a')]),
              ModelConfig(id: 'm2', modelId: 'model-b', headers: const [KeyValue('X-Safe', 'ok')]),
            ],
          ),
        ],
        work: const WorkPreferences(
          syncedProvidersByNode: {
            'n1': ['p1'],
          },
        ),
      );
      final node = WorkNode(id: 'n1', name: 'Node', address: '10.0.0.1');
      final svc = WorkSyncService();
      final ext = svc.extractForNode(node: node, settings: settings, deviceId: 'dev-1');

      final provSecret = ext.secretPlane['providers']['p1'] as Map<String, dynamic>;
      expect((provSecret['secret_headers'] as Map).containsKey('X-Model-Token'), isFalse);
      expect((provSecret['secret_headers'] as Map)['X-Provider-Secret'], 'prov-sec');
      expect((provSecret['model_secret_headers'] as Map)['model-a'], {'X-Model-Token': 'tok-a'});

      final vaultPayload = ext.entities.single.payload;
      expect((vaultPayload['secret_headers'] as Map).containsKey('X-Model-Token'), isFalse);
      final models = vaultPayload['models'] as List;
      final modelA = models.firstWhere((m) => m['id'] == 'model-a') as Map;
      final modelB = models.firstWhere((m) => m['id'] == 'model-b') as Map;
      expect((modelA['headers'] as Map)['X-Model-Token'], 'tok-a');
      expect(modelB['headers'], {'X-Safe': 'ok'});

      final configJson = jsonEncode(ext.configPlane);
      expect(configJson.contains('tok-a'), isFalse);
      expect(configJson.contains('prov-sec'), isFalse);

      final hlcParts = ext.entities.single.hlc.split(':');
      expect(hlcParts[0].length, 16);
      expect(hlcParts[1].length, 16);

      // Ensure workKeyFingerprint helper remains valid.
      expect(workKeyFingerprint('sk-test'), hasLength(16));
      expect(sha256HexSync(utf8.encode('ok')), hasLength(64));
    });
  });

  group('ApprovalDock widget fixes', () {
    testWidgets('supports queue pager, multiSelect FilterChip, required answer gating, and Claude MCP chip', (
      tester,
    ) async {
      Map<String, List<String>>? submittedAnswers;
      const req1 = WorkApprovalRequest(
        approvalId: 'ap-ms',
        sessionId: 's1',
        kind: 'user_input',
        riskLevel: WorkRiskLevel.l0,
        title: 'Choose options',
        questions: [
          WorkUserInputQuestion(
            id: 'langs',
            question: 'Languages?',
            multiSelect: true,
            options: [
              WorkUserInputOption(label: 'Dart'),
              WorkUserInputOption(label: 'Go'),
            ],
          ),
        ],
        seq: 1,
      );
      const req2 = WorkApprovalRequest(
        approvalId: 'ap-mcp',
        sessionId: 's1',
        kind: 'mcp_tool',
        riskLevel: WorkRiskLevel.l1,
        title: 'mcp__github__create_issue',
        command: '{"title":"bug"}',
        seq: 2,
      );

      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: Scaffold(
            body: ApprovalDock(
              approvals: const [req1, req2],
              onRespond: (id, decision, {rulePattern, feedback, answers}) async {
                submittedAnswers = answers;
              },
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();

      // Submit disabled until answered.
      final submitBtn = tester.widget<FilledButton>(find.byKey(const ValueKey('approval-user-input-submit')));
      expect(submitBtn.onPressed, isNull);

      // Page to second approval and verify Claude mcp__ server/tool parsing.
      expect(find.text('1/2'), findsOneWidget);
      await tester.tap(find.byKey(const ValueKey('approval-pager-next')));
      await tester.pumpAndSettle();
      expect(find.text('2/2'), findsOneWidget);
      expect(find.text('github'), findsOneWidget);
      expect(find.textContaining('create_issue'), findsWidgets);

      // Verify empty inline steer disables send button.
      await tester.tap(find.byKey(const ValueKey('approval-deny-steer')));
      await tester.pumpAndSettle();
      final steerSendBtn = tester.widget<FilledButton>(find.byKey(const ValueKey('approval-steer-submit')));
      expect(steerSendBtn.onPressed, isNull);

      // Page back to multiSelect user_input card, pick both options + custom Other.
      await tester.tap(find.byKey(const ValueKey('approval-pager-prev')));
      await tester.pumpAndSettle();
      await tester.tap(find.text('Dart'));
      await tester.tap(find.text('Go'));
      await tester.enterText(find.byKey(const ValueKey('approval-user-input-field-ap-ms-langs')), 'Rust');
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('approval-user-input-submit')));
      await tester.pumpAndSettle();
      expect(submittedAnswers, {
        'langs': ['Dart', 'Go', 'Rust'],
      });
    });

    testWidgets('ApprovalInlineCard labels resolved user_input as Answered/Skipped', (tester) async {
      const answered = WorkApprovalRequest(
        approvalId: 'a1',
        sessionId: 's1',
        kind: 'user_input',
        riskLevel: WorkRiskLevel.l0,
        title: 'Question 1',
        resolved: true,
        decision: WorkApprovalDecision.allowOnce,
        seq: 1,
      );
      const skipped = WorkApprovalRequest(
        approvalId: 'a2',
        sessionId: 's1',
        kind: 'user_input',
        riskLevel: WorkRiskLevel.l0,
        title: 'Question 2',
        resolved: true,
        decision: WorkApprovalDecision.deny,
        seq: 2,
      );

      await tester.pumpWidget(
        MaterialApp(
          theme: MewTheme.light(0),
          home: const Scaffold(
            body: Column(
              children: [
                ApprovalInlineCard(request: answered),
                ApprovalInlineCard(request: skipped),
              ],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.textContaining(RegExp(r'已回答|Answered')), findsOneWidget);
      expect(find.textContaining(RegExp(r'已跳过|Skipped')), findsOneWidget);
    });
  });
}
