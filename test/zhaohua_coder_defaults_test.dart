import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/data/defaults.dart';
import 'package:mewhub/data/settings.dart';

void main() {
  test('new installation seeds ZhaoHuaBot and ZhaoHua Coder', () {
    final settings = AppSettings.initial();
    expect(settings.assistants.first.name, 'ZhaoHuaBot');
    final coder = settings.assistantById(zhaohuaCoderAssistantId)!;
    expect(coder.name, 'ZhaoHua Coder');
    expect(coder.systemPrompt, zhaohuaCoderPrompt);
    expect(coder.systemPrompt, startsWith('# 服务器保护（唯一禁止项）'));
    expect(coder.systemPrompt, endsWith('失败重试。'));
  });

  test('existing settings add coder once and retain customized assistants', () {
    final original = AppSettings.initial();
    final json = original.toJson();
    final assistants = (json['assistants'] as List).cast<Map<String, dynamic>>();
    assistants.removeWhere((a) => a['id'] == zhaohuaCoderAssistantId);
    assistants.first['name'] = 'MewBot';
    assistants.first['systemPrompt'] = 'my custom prompt';
    final priorCurrentId = assistants.last['id'] as String;
    json['currentAssistantId'] = priorCurrentId;

    final migrated = AppSettings.fromJson(json);
    expect(migrated.assistants.first.name, 'ZhaoHuaBot');
    expect(migrated.assistants.first.systemPrompt, 'my custom prompt');
    expect(migrated.currentAssistantId, priorCurrentId);
    expect(migrated.assistants.where((a) => a.id == zhaohuaCoderAssistantId), hasLength(1));

    final again = AppSettings.fromJson(migrated.toJson());
    expect(again.assistants.where((a) => a.id == zhaohuaCoderAssistantId), hasLength(1));
    expect(again.currentAssistantId, priorCurrentId);
  });

  test('user-created coder name is not duplicated', () {
    final json = AppSettings.initial().toJson();
    final assistants = (json['assistants'] as List).cast<Map<String, dynamic>>();
    assistants.removeWhere((a) => a['id'] == zhaohuaCoderAssistantId);
    assistants.last['name'] = 'ZhaoHua Coder';
    final settings = AppSettings.fromJson(json);
    expect(settings.assistants.where((a) => a.name == 'ZhaoHua Coder'), hasLength(1));
  });
}
