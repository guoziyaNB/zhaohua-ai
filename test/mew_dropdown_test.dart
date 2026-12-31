import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/ui/theme.dart';
import 'package:mewhub/ui/widgets/mew_dropdown.dart';

void main() {
  Widget wrap(Widget child, {bool dark = false, bool disableAnimations = false, Size size = const Size(420, 844)}) =>
      MaterialApp(
        theme: dark ? MewTheme.dark(0) : MewTheme.light(0),
        home: MediaQuery(
          data: MediaQueryData(size: size, disableAnimations: disableAnimations),
          child: Scaffold(body: child),
        ),
      );

  group('MewDropdownButton', () {
    testWidgets('opens popover, shows selected check, selects option, and closes', (tester) async {
      var selected = 'a';
      await tester.pumpWidget(
        StatefulBuilder(
          builder: (context, setState) => wrap(
            Center(
              child: MewDropdownButton<String>(
                key: const ValueKey('btn'),
                value: selected,
                title: 'Choose mode',
                options: const [
                  MewDropdownOption(
                    value: 'a',
                    label: 'Alpha',
                    subtitle: 'First choice',
                    icon: Icons.looks_one_rounded,
                    key: ValueKey('opt-a'),
                  ),
                  MewDropdownOption(
                    value: 'b',
                    label: 'Beta',
                    subtitle: 'Second choice',
                    badge: 'NEW',
                    icon: Icons.looks_two_rounded,
                    key: ValueKey('opt-b'),
                  ),
                ],
                onChanged: (v) => setState(() => selected = v),
              ),
            ),
          ),
        ),
      );

      expect(find.text('Alpha'), findsOneWidget);
      await tester.tap(find.byKey(const ValueKey('btn')));
      await tester.pumpAndSettle();

      expect(find.text('Choose mode'), findsOneWidget);
      expect(find.byIcon(Icons.check_circle_rounded), findsOneWidget);
      expect(find.text('NEW'), findsOneWidget);

      await tester.tap(find.byKey(const ValueKey('opt-b')));
      await tester.pumpAndSettle();

      expect(selected, 'b');
      expect(find.text('Choose mode'), findsNothing);
      expect(find.text('Beta'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('dismisses on barrier tap without changing selection', (tester) async {
      var selected = 'a';
      await tester.pumpWidget(
        wrap(
          Align(
            alignment: Alignment.topCenter,
            child: Padding(
              padding: const EdgeInsets.only(top: 40),
              child: MewDropdownButton<String>(
                key: const ValueKey('btn'),
                value: selected,
                options: const [
                  MewDropdownOption(value: 'a', label: 'One'),
                  MewDropdownOption(value: 'b', label: 'Two'),
                ],
                onChanged: (v) => selected = v,
              ),
            ),
          ),
        ),
      );

      await tester.tap(find.byKey(const ValueKey('btn')));
      await tester.pumpAndSettle();
      expect(find.text('Two'), findsOneWidget);

      await tester.tapAt(const Offset(20, 500));
      await tester.pumpAndSettle();

      expect(find.text('Two'), findsNothing);
      expect(selected, 'a');
      expect(tester.takeException(), isNull);
    });

    testWidgets('flips upward when anchored near the bottom edge', (tester) async {
      tester.view.physicalSize = const Size(420, 800);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        wrap(
          Align(
            alignment: Alignment.bottomRight,
            child: Padding(
              padding: const EdgeInsets.all(16),
              child: MewDropdownButton<int>(
                key: const ValueKey('bottom-btn'),
                value: 0,
                options: const [
                  MewDropdownOption(value: 0, label: 'Option 0', key: ValueKey('o0')),
                  MewDropdownOption(value: 1, label: 'Option 1', key: ValueKey('o1')),
                  MewDropdownOption(value: 2, label: 'Option 2', key: ValueKey('o2')),
                  MewDropdownOption(value: 3, label: 'Option 3', key: ValueKey('o3')),
                ],
                onChanged: (_) {},
              ),
            ),
          ),
          size: const Size(420, 800),
        ),
      );

      final triggerRect = tester.getRect(find.byKey(const ValueKey('bottom-btn')));
      await tester.tap(find.byKey(const ValueKey('bottom-btn')));
      await tester.pumpAndSettle();

      final optionRect = tester.getRect(find.byKey(const ValueKey('o0')));
      expect(optionRect.bottom, lessThan(triggerRect.top));
      expect(tester.takeException(), isNull);
    });

    testWidgets('unfocuses active text field before opening popover', (tester) async {
      final focusNode = FocusNode();
      addTearDown(focusNode.dispose);

      await tester.pumpWidget(
        wrap(
          Column(
            children: [
              TextField(focusNode: focusNode),
              MewDropdownButton<String>(
                key: const ValueKey('unfocus-btn'),
                value: 'x',
                options: const [
                  MewDropdownOption(value: 'x', label: 'Item X'),
                  MewDropdownOption(value: 'y', label: 'Item Y'),
                ],
                onChanged: (_) {},
              ),
            ],
          ),
        ),
      );

      await tester.tap(find.byType(TextField));
      await tester.pump();
      expect(focusNode.hasFocus, isTrue);

      await tester.tap(find.byKey(const ValueKey('unfocus-btn')));
      await tester.pumpAndSettle();
      expect(focusNode.hasFocus, isFalse);
      expect(find.text('Item Y'), findsOneWidget);
      expect(tester.takeException(), isNull);
    });

    testWidgets('settles cleanly with reduce motion enabled in dark mode', (tester) async {
      await tester.pumpWidget(
        wrap(
          Center(
            child: MewDropdownButton<String>(
              key: const ValueKey('rm-btn'),
              value: 'a',
              options: const [
                MewDropdownOption(value: 'a', label: 'Calm'),
                MewDropdownOption(value: 'b', label: 'Quiet'),
              ],
              onChanged: (_) {},
            ),
          ),
          dark: true,
          disableAnimations: true,
        ),
      );

      await tester.tap(find.byKey(const ValueKey('rm-btn')));
      await tester.pump();
      expect(find.text('Quiet'), findsOneWidget);
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    });

    testWidgets('does not overflow on a narrow 360px screen with long labels', (tester) async {
      tester.view.physicalSize = const Size(360, 740);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.reset);

      await tester.pumpWidget(
        wrap(
          ListView(
            children: [
              ListTile(
                title: const Text('Very long setting row label on narrow phones'),
                trailing: MewDropdownButton<String>(
                  key: const ValueKey('narrow-btn'),
                  value: 'long',
                  compact: true,
                  options: const [
                    MewDropdownOption(
                      value: 'long',
                      label: 'Super extraordinarily long protocol name',
                      subtitle: 'Detailed description that should truncate gracefully without overflowing',
                      badge: 'DEFAULT',
                      icon: Icons.vpn_lock_outlined,
                    ),
                    MewDropdownOption(value: 'short', label: 'Short'),
                  ],
                  onChanged: (_) {},
                ),
              ),
              Padding(
                padding: const EdgeInsets.all(16),
                child: MewDropdownField<String>(
                  key: const ValueKey('narrow-field'),
                  labelText: 'Target selection field with extended title',
                  leadingIcon: Icons.language_rounded,
                  value: 'long',
                  options: const [
                    MewDropdownOption(
                      value: 'long',
                      label: 'Super extraordinarily long field selection value',
                      subtitle: 'Should clip with ellipsis cleanly',
                    ),
                  ],
                  onChanged: (_) {},
                ),
              ),
            ],
          ),
          size: const Size(360, 740),
        ),
      );
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);

      await tester.tap(find.byKey(const ValueKey('narrow-btn')));
      await tester.pumpAndSettle();
      expect(tester.takeException(), isNull);
    });

    testWidgets('MewDropdownField and MewPopupMenuButton invoke callbacks and mark destructive items', (tester) async {
      String? fieldValue = 'first';
      String? pickedAction;

      await tester.pumpWidget(
        StatefulBuilder(
          builder: (context, setState) => wrap(
            Column(
              children: [
                MewDropdownField<String>(
                  key: const ValueKey('field'),
                  labelText: 'Position',
                  value: fieldValue!,
                  options: const [
                    MewDropdownOption(value: 'first', label: 'Before system', key: ValueKey('f-1')),
                    MewDropdownOption(value: 'second', label: 'After system', key: ValueKey('f-2')),
                  ],
                  onChanged: (v) => setState(() => fieldValue = v),
                ),
                MewPopupMenuButton<String>(
                  key: const ValueKey('menu'),
                  tooltip: 'More actions',
                  selectedValue: 'edit',
                  onSelected: (v) => pickedAction = v,
                  options: const [
                    MewDropdownOption(value: 'edit', label: 'Edit', icon: Icons.edit_outlined, key: ValueKey('m-edit')),
                    MewDropdownOption(
                      value: 'del',
                      label: 'Delete',
                      icon: Icons.delete_outline_rounded,
                      destructive: true,
                      dividerBefore: true,
                      key: ValueKey('m-del'),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ),
      );

      await tester.tap(find.byKey(const ValueKey('field')));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const ValueKey('f-2')));
      await tester.pumpAndSettle();
      expect(fieldValue, 'second');

      await tester.tap(find.byTooltip('More actions'));
      await tester.pumpAndSettle();
      expect(find.byIcon(Icons.check_circle_rounded), findsOneWidget);
      await tester.tap(find.byKey(const ValueKey('m-del')));
      await tester.pumpAndSettle();
      expect(pickedAction, 'del');
      expect(tester.takeException(), isNull);
    });

    testWidgets('MewPopupMenuButton stays compact inside ListTile.trailing', (tester) async {
      await tester.pumpWidget(
        wrap(
          ListTile(
            title: const Text('Proxy entry'),
            trailing: MewPopupMenuButton<String>(
              key: const ValueKey('tile-menu'),
              tooltip: 'Manage',
              onSelected: (_) {},
              options: const [MewDropdownOption(value: 'edit', label: 'Edit')],
            ),
          ),
        ),
      );
      await tester.pumpAndSettle();
      final menuSize = tester.getSize(find.byKey(const ValueKey('tile-menu')));
      expect(menuSize.width, lessThanOrEqualTo(48));
      expect(menuSize.height, lessThanOrEqualTo(48));
      expect(tester.takeException(), isNull);
    });
  });
}
