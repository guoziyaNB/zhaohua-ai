import '../ai/provider_config.dart';
import '../core/accent_colors.dart';
import '../core/i18n.dart';
import '../core/util.dart';
import 'assistant.dart';
import 'chat_folder.dart';
import 'defaults.dart';
import 'models_misc.dart';
import 'network_settings.dart';
import 'proxy_config.dart';

enum ThemeModePref { system, light, dark }

enum ChatFont { system, serif, mono }

class DisplaySettings {
  const DisplaySettings({
    this.userName = 'Mew',
    this.userAvatar = '',
    this.conversationSortByCreation = false,
    this.showUserAvatar = true,
    this.showModelName = true,
    this.showTokenUsage = true,
    this.showTimestamps = false,
    this.showThinking = true,
    this.autoCollapseThinking = true,
    this.fontScale = 1.0,
    this.chatFont = ChatFont.system,
    this.sendOnEnter = false,
    this.haptics = true,
    this.autoScroll = true,
    this.latex = true,
    this.codeWrap = false,
    this.codeLineNumbers = false,
    this.bubbleAssistant = false,
    this.showMessageJumper = true,
    this.notifyOnFinish = false,
    this.autoPlayTts = false,
    this.pasteLongTextAsFile = false,
    this.longTextThreshold = 2000,
  });

  final String userName;
  final String userAvatar;
  final bool conversationSortByCreation;
  final bool showUserAvatar;
  final bool showModelName;
  final bool showTokenUsage;
  final bool showTimestamps;
  final bool showThinking;
  final bool autoCollapseThinking;
  final double fontScale;
  final ChatFont chatFont;
  final bool sendOnEnter;
  final bool haptics;
  final bool autoScroll;
  final bool latex;
  final bool codeWrap;
  final bool codeLineNumbers;
  final bool bubbleAssistant;
  final bool showMessageJumper;
  final bool notifyOnFinish;
  final bool autoPlayTts;
  final bool pasteLongTextAsFile;
  final int longTextThreshold;

  DisplaySettings copyWith({
    String? userName,
    String? userAvatar,
    bool? conversationSortByCreation,
    bool? showUserAvatar,
    bool? showModelName,
    bool? showTokenUsage,
    bool? showTimestamps,
    bool? showThinking,
    bool? autoCollapseThinking,
    double? fontScale,
    ChatFont? chatFont,
    bool? sendOnEnter,
    bool? haptics,
    bool? autoScroll,
    bool? latex,
    bool? codeWrap,
    bool? codeLineNumbers,
    bool? bubbleAssistant,
    bool? showMessageJumper,
    bool? notifyOnFinish,
    bool? autoPlayTts,
    bool? pasteLongTextAsFile,
    int? longTextThreshold,
  }) => DisplaySettings(
    userName: userName ?? this.userName,
    userAvatar: userAvatar ?? this.userAvatar,
    conversationSortByCreation: conversationSortByCreation ?? this.conversationSortByCreation,
    showUserAvatar: showUserAvatar ?? this.showUserAvatar,
    showModelName: showModelName ?? this.showModelName,
    showTokenUsage: showTokenUsage ?? this.showTokenUsage,
    showTimestamps: showTimestamps ?? this.showTimestamps,
    showThinking: showThinking ?? this.showThinking,
    autoCollapseThinking: autoCollapseThinking ?? this.autoCollapseThinking,
    fontScale: fontScale ?? this.fontScale,
    chatFont: chatFont ?? this.chatFont,
    sendOnEnter: sendOnEnter ?? this.sendOnEnter,
    haptics: haptics ?? this.haptics,
    autoScroll: autoScroll ?? this.autoScroll,
    latex: latex ?? this.latex,
    codeWrap: codeWrap ?? this.codeWrap,
    codeLineNumbers: codeLineNumbers ?? this.codeLineNumbers,
    bubbleAssistant: bubbleAssistant ?? this.bubbleAssistant,
    showMessageJumper: showMessageJumper ?? this.showMessageJumper,
    notifyOnFinish: notifyOnFinish ?? this.notifyOnFinish,
    autoPlayTts: autoPlayTts ?? this.autoPlayTts,
    pasteLongTextAsFile: pasteLongTextAsFile ?? this.pasteLongTextAsFile,
    longTextThreshold: longTextThreshold ?? this.longTextThreshold,
  );

  factory DisplaySettings.fromJson(Map<String, dynamic> j) => DisplaySettings(
    userName: asStr(j['userName']).trim().isEmpty || asStr(j['userName']) == 'MewHub' ? 'Mew' : asStr(j['userName']),
    userAvatar: asStr(j['userAvatar']),
    conversationSortByCreation: asBool(j['conversationSortByCreation']),
    showUserAvatar: asBool(j['showUserAvatar'], true),
    showModelName: asBool(j['showModelName'], true),
    showTokenUsage: asBool(j['showTokenUsage'], true),
    showTimestamps: asBool(j['showTimestamps']),
    showThinking: asBool(j['showThinking'], true),
    autoCollapseThinking: asBool(j['autoCollapseThinking'], true),
    fontScale: asDouble(j['fontScale'], 1.0),
    chatFont: enumByName(ChatFont.values, j['chatFont'], ChatFont.system),
    sendOnEnter: asBool(j['sendOnEnter']),
    haptics: asBool(j['haptics'], true),
    autoScroll: asBool(j['autoScroll'], true),
    latex: asBool(j['latex'], true),
    codeWrap: asBool(j['codeWrap']),
    codeLineNumbers: asBool(j['codeLineNumbers']),
    bubbleAssistant: asBool(j['bubbleAssistant']),
    showMessageJumper: asBool(j['showMessageJumper'], true),
    notifyOnFinish: asBool(j['notifyOnFinish']),
    autoPlayTts: asBool(j['autoPlayTts']),
    pasteLongTextAsFile: asBool(j['pasteLongTextAsFile']),
    longTextThreshold: asInt(j['longTextThreshold'], 2000),
  );

  Map<String, dynamic> toJson() => {
    'userName': userName,
    'userAvatar': userAvatar,
    'conversationSortByCreation': conversationSortByCreation,
    'showUserAvatar': showUserAvatar,
    'showModelName': showModelName,
    'showTokenUsage': showTokenUsage,
    'showTimestamps': showTimestamps,
    'showThinking': showThinking,
    'autoCollapseThinking': autoCollapseThinking,
    'fontScale': fontScale,
    'chatFont': chatFont.name,
    'sendOnEnter': sendOnEnter,
    'haptics': haptics,
    'autoScroll': autoScroll,
    'latex': latex,
    'codeWrap': codeWrap,
    'codeLineNumbers': codeLineNumbers,
    'bubbleAssistant': bubbleAssistant,
    'showMessageJumper': showMessageJumper,
    'notifyOnFinish': notifyOnFinish,
    'autoPlayTts': autoPlayTts,
    'pasteLongTextAsFile': pasteLongTextAsFile,
    'longTextThreshold': longTextThreshold,
  };
}

class TtsSettings {
  const TtsSettings({this.rate = 0.5, this.pitch = 1.0, this.language = '', this.onlyQuoted = false});
  final double rate;
  final double pitch;
  final String language;
  final bool onlyQuoted;

  TtsSettings copyWith({double? rate, double? pitch, String? language, bool? onlyQuoted}) => TtsSettings(
    rate: rate ?? this.rate,
    pitch: pitch ?? this.pitch,
    language: language ?? this.language,
    onlyQuoted: onlyQuoted ?? this.onlyQuoted,
  );

  factory TtsSettings.fromJson(Map<String, dynamic> j) => TtsSettings(
    rate: asDouble(j['rate'], 0.5),
    pitch: asDouble(j['pitch'], 1.0),
    language: asStr(j['language']),
    onlyQuoted: asBool(j['onlyQuoted']),
  );

  Map<String, dynamic> toJson() => {'rate': rate, 'pitch': pitch, 'language': language, 'onlyQuoted': onlyQuoted};
}

/// Global webhook notification settings for remote Work Mode alerts.
class WorkWebhookSettings {
  const WorkWebhookSettings({
    this.enabled = false,
    this.provider = 'bark',
    this.url = '',
    this.token = '',
    this.chatId = '',
  });

  static const supportedProviders = ['bark', 'ntfy', 'gotify', 'telegram', 'pushdeer', 'custom'];

  final bool enabled;

  /// One of: `'bark'`, `'ntfy'`, `'gotify'`, `'telegram'`, `'pushdeer'`, `'custom'`.
  final String provider;
  final String url;
  final String token;
  final String chatId;

  bool get configured =>
      enabled &&
      (url.trim().isNotEmpty || (provider == 'telegram' && token.trim().isNotEmpty && chatId.trim().isNotEmpty));

  WorkWebhookSettings copyWith({bool? enabled, String? provider, String? url, String? token, String? chatId}) =>
      WorkWebhookSettings(
        enabled: enabled ?? this.enabled,
        provider: provider ?? this.provider,
        url: url ?? this.url,
        token: token ?? this.token,
        chatId: chatId ?? this.chatId,
      );

  factory WorkWebhookSettings.fromJson(Map<String, dynamic> j) {
    final raw = asStr(j['provider'], 'bark').trim().toLowerCase();
    return WorkWebhookSettings(
      enabled: asBool(j['enabled']),
      provider: supportedProviders.contains(raw) ? raw : 'bark',
      url: asStr(j['url']),
      token: asStr(j['token']),
      chatId: asStr(j['chatId']),
    );
  }

  Map<String, dynamic> toJson({bool withSecrets = true}) => {
    'enabled': enabled,
    'provider': provider,
    'url': url,
    'token': withSecrets ? token : '',
    'chatId': chatId,
  };
}

/// Persisted Work Mode preferences, including per-node sync allowlists.
class WorkPreferences {
  const WorkPreferences({
    this.showHeaderSwitch = true,
    this.defaultApprovalPolicy = 'ask',
    this.globalWebhook = const WorkWebhookSettings(),
    this.syncedProvidersByNode = const {},
    this.syncedMcpByNode = const {},
    this.pinnedWorkspacesByNode = const {},
    this.syncSearchByNode = const {},
    this.syncPromptsByNode = const {},
    this.preferredMirrorPrefix = '',
    this.activeNodeId = '',
    this.defaultReasoningEffort = 'high',
    this.defaultExecutionTier = 'standard',
    this.githubUsername = '',
    this.githubAvatarUrl = '',
    this.githubDefaultCloneDir = '~/projects',
    this.syncGithubTokenToNodes = true,
  });

  static const supportedPolicies = ['plan', 'ask', 'sandbox_auto', 'full_bypass'];

  final bool showHeaderSwitch;

  /// One of: `'plan'`, `'ask'`, `'sandbox_auto'`, `'full_bypass'`.
  final String defaultApprovalPolicy;
  final WorkWebhookSettings globalWebhook;
  final Map<String, List<String>> syncedProvidersByNode;
  final Map<String, List<String>> syncedMcpByNode;
  final Map<String, List<String>> pinnedWorkspacesByNode;
  final Map<String, bool> syncSearchByNode;
  final Map<String, bool> syncPromptsByNode;
  final String preferredMirrorPrefix;
  final String activeNodeId;
  final String defaultReasoningEffort;
  final String defaultExecutionTier;
  final String githubUsername;
  final String githubAvatarUrl;
  final String githubDefaultCloneDir;
  final bool syncGithubTokenToNodes;

  List<String> syncedProvidersFor(String nodeId) => syncedProvidersByNode[nodeId] ?? const [];
  List<String> syncedMcpFor(String nodeId) => syncedMcpByNode[nodeId] ?? const [];
  List<String> pinnedWorkspacesFor(String nodeId) => pinnedWorkspacesByNode[nodeId] ?? const [];
  bool syncSearchFor(String nodeId) => syncSearchByNode[nodeId] ?? false;
  bool syncPromptsFor(String nodeId) => syncPromptsByNode[nodeId] ?? false;

  WorkPreferences copyWith({
    bool? showHeaderSwitch,
    String? defaultApprovalPolicy,
    WorkWebhookSettings? globalWebhook,
    Map<String, List<String>>? syncedProvidersByNode,
    Map<String, List<String>>? syncedMcpByNode,
    Map<String, List<String>>? pinnedWorkspacesByNode,
    Map<String, bool>? syncSearchByNode,
    Map<String, bool>? syncPromptsByNode,
    String? preferredMirrorPrefix,
    String? activeNodeId,
    String? defaultReasoningEffort,
    String? defaultExecutionTier,
    String? githubUsername,
    String? githubAvatarUrl,
    String? githubDefaultCloneDir,
    bool? syncGithubTokenToNodes,
  }) => WorkPreferences(
    showHeaderSwitch: showHeaderSwitch ?? this.showHeaderSwitch,
    defaultApprovalPolicy: defaultApprovalPolicy ?? this.defaultApprovalPolicy,
    globalWebhook: globalWebhook ?? this.globalWebhook,
    syncedProvidersByNode: syncedProvidersByNode ?? this.syncedProvidersByNode,
    syncedMcpByNode: syncedMcpByNode ?? this.syncedMcpByNode,
    pinnedWorkspacesByNode: pinnedWorkspacesByNode ?? this.pinnedWorkspacesByNode,
    syncSearchByNode: syncSearchByNode ?? this.syncSearchByNode,
    syncPromptsByNode: syncPromptsByNode ?? this.syncPromptsByNode,
    preferredMirrorPrefix: preferredMirrorPrefix ?? this.preferredMirrorPrefix,
    activeNodeId: activeNodeId ?? this.activeNodeId,
    defaultReasoningEffort: defaultReasoningEffort ?? this.defaultReasoningEffort,
    defaultExecutionTier: defaultExecutionTier ?? this.defaultExecutionTier,
    githubUsername: githubUsername ?? this.githubUsername,
    githubAvatarUrl: githubAvatarUrl ?? this.githubAvatarUrl,
    githubDefaultCloneDir: githubDefaultCloneDir ?? this.githubDefaultCloneDir,
    syncGithubTokenToNodes: syncGithubTokenToNodes ?? this.syncGithubTokenToNodes,
  );

  factory WorkPreferences.fromJson(Map<String, dynamic> j) {
    final rawPolicy = asStr(j['defaultApprovalPolicy'], 'ask').trim().toLowerCase();
    final rawCloneDir = asStr(j['githubDefaultCloneDir'], '~/projects').trim();
    final rawEffort = asStr(j['defaultReasoningEffort'], 'high').trim().toLowerCase();
    final rawTier = asStr(j['defaultExecutionTier'], 'standard').trim().toLowerCase();
    return WorkPreferences(
      showHeaderSwitch: asBool(j['showHeaderSwitch'], true),
      defaultApprovalPolicy: supportedPolicies.contains(rawPolicy) ? rawPolicy : 'ask',
      globalWebhook: WorkWebhookSettings.fromJson(asMap(j['globalWebhook'])),
      syncedProvidersByNode: _parseStringListMap(j['syncedProvidersByNode']),
      syncedMcpByNode: _parseStringListMap(j['syncedMcpByNode']),
      pinnedWorkspacesByNode: _parseStringListMap(j['pinnedWorkspacesByNode']),
      syncSearchByNode: _parseBoolMap(j['syncSearchByNode']),
      syncPromptsByNode: _parseBoolMap(j['syncPromptsByNode']),
      preferredMirrorPrefix: asStr(j['preferredMirrorPrefix']),
      activeNodeId: asStr(j['activeNodeId']),
      defaultReasoningEffort: rawEffort.isEmpty ? 'high' : rawEffort,
      defaultExecutionTier: rawTier == 'ultra' ? 'ultra' : 'standard',
      githubUsername: asStr(j['githubUsername']),
      githubAvatarUrl: asStr(j['githubAvatarUrl']),
      githubDefaultCloneDir: rawCloneDir.isEmpty ? '~/projects' : rawCloneDir,
      syncGithubTokenToNodes: asBool(j['syncGithubTokenToNodes'], true),
    );
  }

  Map<String, dynamic> toJson({bool withSecrets = true}) => {
    'showHeaderSwitch': showHeaderSwitch,
    'defaultApprovalPolicy': defaultApprovalPolicy,
    'globalWebhook': globalWebhook.toJson(withSecrets: withSecrets),
    'syncedProvidersByNode': syncedProvidersByNode,
    'syncedMcpByNode': syncedMcpByNode,
    'pinnedWorkspacesByNode': pinnedWorkspacesByNode,
    'syncSearchByNode': syncSearchByNode,
    'syncPromptsByNode': syncPromptsByNode,
    'preferredMirrorPrefix': preferredMirrorPrefix,
    'activeNodeId': activeNodeId,
    'defaultReasoningEffort': defaultReasoningEffort,
    'defaultExecutionTier': defaultExecutionTier,
    'githubUsername': githubUsername,
    'githubAvatarUrl': githubAvatarUrl,
    'githubDefaultCloneDir': githubDefaultCloneDir,
    'syncGithubTokenToNodes': syncGithubTokenToNodes,
  };

  static Map<String, List<String>> _parseStringListMap(dynamic raw) {
    final map = asMap(raw);
    return {
      for (final entry in map.entries)
        entry.key: asList(entry.value).map((e) => e.toString()).where((e) => e.isNotEmpty).toList(),
    };
  }

  static Map<String, bool> _parseBoolMap(dynamic raw) {
    final map = asMap(raw);
    return {for (final entry in map.entries) entry.key: asBool(entry.value)};
  }
}

/// Reusable prompt snippet shown in the composer quick-prompt library and `/` bar.
class PromptTemplate {
  PromptTemplate({
    String? id,
    required this.title,
    required this.content,
    this.icon = 'auto_awesome',
    this.isBuiltIn = false,
  }) : id = id ?? newId();

  final String id;
  final String title;
  final String content;
  final String icon;
  final bool isBuiltIn;

  PromptTemplate copyWith({String? title, String? content, String? icon, bool? isBuiltIn}) => PromptTemplate(
    id: id,
    title: title ?? this.title,
    content: content ?? this.content,
    icon: icon ?? this.icon,
    isBuiltIn: isBuiltIn ?? this.isBuiltIn,
  );

  factory PromptTemplate.fromJson(Map<String, dynamic> j) => PromptTemplate(
    id: asStrOrNull(j['id']),
    title: asStr(j['title']),
    content: asStr(j['content']),
    icon: asStr(j['icon'], 'auto_awesome'),
    isBuiltIn: asBool(j['isBuiltIn']),
  );

  Map<String, dynamic> toJson() => {
    'id': id,
    'title': title,
    'content': content,
    'icon': icon,
    if (isBuiltIn) 'isBuiltIn': true,
  };
}

/// Six curated bilingual starter prompts available out of the box.
List<PromptTemplate> builtInPromptTemplates() => [
  PromptTemplate(
    id: 'builtin-polish',
    title: t('润色表达', 'Polish writing'),
    content: t(
      '请帮我润色下面这段文字，保持原意不变，让表达更自然、清晰、有条理：\n\n',
      'Please polish the following text so it reads more clearly, naturally, and smoothly while preserving the original meaning:\n\n',
    ),
    icon: 'edit_note',
    isBuiltIn: true,
  ),
  PromptTemplate(
    id: 'builtin-translate',
    title: t('双语翻译', 'Translate'),
    content: t(
      '请将以下内容自然准确地翻译成中文（如果本身是中文则翻译成地道英文）：\n\n',
      'Please translate the following naturally and accurately into English (or Simplified Chinese if already English):\n\n',
    ),
    icon: 'translate',
    isBuiltIn: true,
  ),
  PromptTemplate(
    id: 'builtin-code-review',
    title: t('代码审查', 'Code review'),
    content: t(
      '请审查下面这段代码，指出潜在 Bug、边界情况和性能或可读性改进建议：\n\n',
      'Please review the following code and highlight potential bugs, edge cases, and readability or performance improvements:\n\n',
    ),
    icon: 'code',
    isBuiltIn: true,
  ),
  PromptTemplate(
    id: 'builtin-summarize',
    title: t('提炼总结', 'Summarize'),
    content: t(
      '请用简洁的要点总结以下内容的核心结论与关键信息：\n\n',
      'Please summarize the key takeaways and core points of the following in concise bullet points:\n\n',
    ),
    icon: 'summarize',
    isBuiltIn: true,
  ),
  PromptTemplate(
    id: 'builtin-explain',
    title: t('深度讲解', 'Deep explain'),
    content: t(
      '请由浅入深地解释下面的概念，先给一个直观比喻，再讲核心原理和常见误区：\n\n',
      'Please explain the following from first principles: start with an intuitive analogy, then cover core mechanics and common pitfalls:\n\n',
    ),
    icon: 'school',
    isBuiltIn: true,
  ),
  PromptTemplate(
    id: 'builtin-outline',
    title: t('结构化大纲', 'Structured outline'),
    content: t(
      '请围绕下面这个主题，生成一份逻辑清晰、可直接落地的结构化大纲：\n\n',
      'Please create a clear, well-structured, actionable outline for the following topic:\n\n',
    ),
    icon: 'format_list_bulleted',
    isBuiltIn: true,
  ),
];

class AppSettings {
  AppSettings({
    this.themeMode = ThemeModePref.system,
    this.language = AppLang.system,
    this.accentIndex = defaultAccentIndex,
    this.providers = const [],
    this.assistants = const [],
    required this.currentAssistantId,
    this.chatModelId,
    this.titleModelId,
    this.translateModelId,
    this.suggestionModelId,
    this.ocrModelId,
    this.imageModelId,
    this.lastImageGenModelId,
    this.lastImageGenSize = '1024x1024',
    this.compressModelId,
    this.titlePrompt = defaultTitlePrompt,
    this.suggestionPrompt = defaultSuggestionPrompt,
    this.translatePrompt = defaultTranslatePrompt,
    this.ocrPrompt = defaultOcrPrompt,
    this.compressPrompt = defaultCompressPrompt,
    this.autoCompress = true,
    this.autoCompressThreshold = 98,
    this.autoTitle = true,
    this.suggestions = true,
    this.favoriteModelIds = const [],
    this.searchServices = const [],
    this.searchServiceIndex = 0,
    this.mcpServers = const [],
    this.lorebooks = const [],
    this.modes = const [],
    this.quickMessages = const [],
    this.customPromptTemplates = const [],
    this.chatFolders = const [],
    this.display = const DisplaySettings(),
    this.tts = const TtsSettings(),
    this.webDav = const WebDavConfig(),
    this.proxies = const [],
    this.defaultProxyId = '',
    this.userAgent = '',
    this.proxy = '',
    this.autoRetry = true,
    this.network = const NetworkSettings(),
    this.translateTarget = 'zh-CN',
    this.onboarded = false,
    this.lastBackupAt,
    this.lastChatModelId,
    this.lastReasoning,
    this.work = const WorkPreferences(),
  });

  final ThemeModePref themeMode;
  final AppLang language;
  final int accentIndex;
  final List<ProviderConfig> providers;
  final List<Assistant> assistants;
  final String currentAssistantId;
  final String? chatModelId;
  final String? titleModelId;
  final String? translateModelId;
  final String? suggestionModelId;
  final String? ocrModelId;
  final String? imageModelId;
  final String? lastImageGenModelId;
  final String lastImageGenSize;
  final String? compressModelId;
  final String titlePrompt;
  final String suggestionPrompt;
  final String translatePrompt;
  final String ocrPrompt;
  final String compressPrompt;
  final bool autoCompress;
  final int autoCompressThreshold;
  final bool autoTitle;
  final bool suggestions;
  final List<String> favoriteModelIds;
  final List<SearchServiceConfig> searchServices;
  final int searchServiceIndex;
  final List<McpServerConfig> mcpServers;
  final List<Lorebook> lorebooks;
  final List<ModeInjection> modes;
  final List<QuickMessage> quickMessages;
  final List<PromptTemplate> customPromptTemplates;
  final List<ChatFolder> chatFolders;
  final DisplaySettings display;
  final TtsSettings tts;
  final WebDavConfig webDav;
  final List<ProxyConfig> proxies;
  final String defaultProxyId;
  final String userAgent;
  final String proxy;
  final bool autoRetry;
  final NetworkSettings network;
  final String translateTarget;
  final bool onboarded;
  final DateTime? lastBackupAt;

  /// Model and reasoning level last picked in a chat. New chats start with
  /// them; picking a default in settings or on an assistant clears them.
  final String? lastChatModelId;
  final ReasoningLevel? lastReasoning;
  final WorkPreferences work;

  /// User custom templates followed by the curated built-in starter prompts.
  List<PromptTemplate> get allPromptTemplates => [...customPromptTemplates, ...builtInPromptTemplates()];

  Assistant get currentAssistant =>
      assistants.firstWhere((a) => a.id == currentAssistantId, orElse: () => assistants.first);

  Assistant? assistantById(String id) {
    for (final a in assistants) {
      if (a.id == id) return a;
    }
    return null;
  }

  SearchServiceConfig? get currentSearch =>
      searchServices.isEmpty ? null : searchServices[searchServiceIndex.clamp(0, searchServices.length - 1)];

  /// Finds a model across all enabled providers.
  ({ProviderConfig provider, ModelConfig model})? findModel(String? id) {
    if (id == null) return null;
    for (final p in providers) {
      for (final m in p.models) {
        if (m.id == id) return (provider: p, model: m);
      }
    }
    return null;
  }

  Iterable<({ProviderConfig provider, ModelConfig model})> allModels({ModelType? type, bool enabledOnly = true}) sync* {
    for (final p in providers) {
      if (enabledOnly && !p.enabled) continue;
      for (final m in p.models) {
        if (type == null || m.type == type) yield (provider: p, model: m);
      }
    }
  }

  AppSettings copyWith({
    ThemeModePref? themeMode,
    AppLang? language,
    int? accentIndex,
    List<ProviderConfig>? providers,
    List<Assistant>? assistants,
    String? currentAssistantId,
    Object? chatModelId = _keep,
    Object? titleModelId = _keep,
    Object? translateModelId = _keep,
    Object? suggestionModelId = _keep,
    Object? ocrModelId = _keep,
    Object? imageModelId = _keep,
    Object? lastImageGenModelId = _keep,
    String? lastImageGenSize,
    Object? compressModelId = _keep,
    String? titlePrompt,
    String? suggestionPrompt,
    String? translatePrompt,
    String? ocrPrompt,
    String? compressPrompt,
    bool? autoCompress,
    int? autoCompressThreshold,
    bool? autoTitle,
    bool? suggestions,
    List<String>? favoriteModelIds,
    List<SearchServiceConfig>? searchServices,
    int? searchServiceIndex,
    List<McpServerConfig>? mcpServers,
    List<Lorebook>? lorebooks,
    List<ModeInjection>? modes,
    List<QuickMessage>? quickMessages,
    List<PromptTemplate>? customPromptTemplates,
    List<ChatFolder>? chatFolders,
    DisplaySettings? display,
    TtsSettings? tts,
    WebDavConfig? webDav,
    List<ProxyConfig>? proxies,
    String? defaultProxyId,
    String? userAgent,
    String? proxy,
    bool? autoRetry,
    NetworkSettings? network,
    String? translateTarget,
    bool? onboarded,
    DateTime? lastBackupAt,
    Object? lastChatModelId = _keep,
    Object? lastReasoning = _keep,
    WorkPreferences? work,
  }) => AppSettings(
    themeMode: themeMode ?? this.themeMode,
    language: language ?? this.language,
    accentIndex: accentIndex ?? this.accentIndex,
    providers: providers ?? this.providers,
    assistants: assistants ?? this.assistants,
    currentAssistantId: currentAssistantId ?? this.currentAssistantId,
    chatModelId: identical(chatModelId, _keep) ? this.chatModelId : chatModelId as String?,
    titleModelId: identical(titleModelId, _keep) ? this.titleModelId : titleModelId as String?,
    translateModelId: identical(translateModelId, _keep) ? this.translateModelId : translateModelId as String?,
    suggestionModelId: identical(suggestionModelId, _keep) ? this.suggestionModelId : suggestionModelId as String?,
    ocrModelId: identical(ocrModelId, _keep) ? this.ocrModelId : ocrModelId as String?,
    imageModelId: identical(imageModelId, _keep) ? this.imageModelId : imageModelId as String?,
    lastImageGenModelId: identical(lastImageGenModelId, _keep)
        ? this.lastImageGenModelId
        : lastImageGenModelId as String?,
    lastImageGenSize: lastImageGenSize ?? this.lastImageGenSize,
    compressModelId: identical(compressModelId, _keep) ? this.compressModelId : compressModelId as String?,
    titlePrompt: titlePrompt ?? this.titlePrompt,
    suggestionPrompt: suggestionPrompt ?? this.suggestionPrompt,
    translatePrompt: translatePrompt ?? this.translatePrompt,
    ocrPrompt: ocrPrompt ?? this.ocrPrompt,
    compressPrompt: compressPrompt ?? this.compressPrompt,
    autoCompress: autoCompress ?? this.autoCompress,
    autoCompressThreshold: autoCompressThreshold ?? this.autoCompressThreshold,
    autoTitle: autoTitle ?? this.autoTitle,
    suggestions: suggestions ?? this.suggestions,
    favoriteModelIds: favoriteModelIds ?? this.favoriteModelIds,
    searchServices: searchServices ?? this.searchServices,
    searchServiceIndex: searchServiceIndex ?? this.searchServiceIndex,
    mcpServers: mcpServers ?? this.mcpServers,
    lorebooks: lorebooks ?? this.lorebooks,
    modes: modes ?? this.modes,
    quickMessages: quickMessages ?? this.quickMessages,
    customPromptTemplates: customPromptTemplates ?? this.customPromptTemplates,
    chatFolders: chatFolders ?? this.chatFolders,
    display: display ?? this.display,
    tts: tts ?? this.tts,
    webDav: webDav ?? this.webDav,
    proxies: proxies ?? this.proxies,
    defaultProxyId: defaultProxyId ?? this.defaultProxyId,
    userAgent: userAgent ?? this.userAgent,
    proxy: proxy ?? this.proxy,
    autoRetry: autoRetry ?? this.autoRetry,
    network: network ?? this.network,
    translateTarget: translateTarget ?? this.translateTarget,
    onboarded: onboarded ?? this.onboarded,
    lastBackupAt: lastBackupAt ?? this.lastBackupAt,
    lastChatModelId: identical(lastChatModelId, _keep) ? this.lastChatModelId : lastChatModelId as String?,
    lastReasoning: identical(lastReasoning, _keep) ? this.lastReasoning : lastReasoning as ReasoningLevel?,
    work: work ?? this.work,
  );

  factory AppSettings.fromJson(Map<String, dynamic> j) {
    final assistants = mapList(j['assistants'], Assistant.fromJson);
    final loadedAssistants = assistants.isEmpty ? defaultAssistants() : assistants;
    var list = [
      for (final assistant in loadedAssistants)
        if (assistant.id == defaultAssistantId)
          assistant.copyWith(
            name: assistant.name == 'Mew' || assistant.name == 'MewBot' ? 'ZhaoHuaBot' : assistant.name,
            avatar: assistant.avatar == 'asset:assets/images/icon.png' ? defaultAssistantAvatar : assistant.avatar,
          )
        else
          assistant,
    ];
    if (!list.any((a) => a.id == zhaohuaCoderAssistantId || a.name.trim() == 'ZhaoHua Coder')) {
      list.insert(1, defaultAssistants()[1]);
    }
    final cur = asStr(j['currentAssistantId']);
    final currentId = list.any((a) => a.id == cur) ? cur : list.first.id;
    final mcpServers = mapList(j['mcpServers'], McpServerConfig.fromJson);
    if (j[_mcpLinkedKey] != true) list = linkOrphanMcpServers(list, mcpServers, currentId);
    return AppSettings(
      themeMode: enumByName(ThemeModePref.values, j['themeMode'], ThemeModePref.system),
      language: enumByName(AppLang.values, j['language'], AppLang.system),
      accentIndex: j.containsKey('accentIndex') ? asInt(j['accentIndex']) : defaultAccentIndex,
      providers: normalizeProviders(
        j['providers'] == null ? defaultProviders() : mapList(j['providers'], ProviderConfig.fromJson),
      ),
      assistants: list,
      currentAssistantId: currentId,
      chatModelId: asStrOrNull(j['chatModelId']),
      titleModelId: asStrOrNull(j['titleModelId']),
      translateModelId: asStrOrNull(j['translateModelId']),
      suggestionModelId: asStrOrNull(j['suggestionModelId']),
      ocrModelId: asStrOrNull(j['ocrModelId']),
      imageModelId: asStrOrNull(j['imageModelId']),
      lastImageGenModelId: asStrOrNull(j['lastImageGenModelId']),
      lastImageGenSize: asStr(j['lastImageGenSize'], '1024x1024'),
      compressModelId: asStrOrNull(j['compressModelId']),
      titlePrompt: asStr(j['titlePrompt'], defaultTitlePrompt),
      suggestionPrompt: asStr(j['suggestionPrompt'], defaultSuggestionPrompt),
      translatePrompt: asStr(j['translatePrompt'], defaultTranslatePrompt),
      ocrPrompt: asStr(j['ocrPrompt'], defaultOcrPrompt),
      compressPrompt: asStr(j['compressPrompt'], defaultCompressPrompt),
      autoCompress: asBool(j['autoCompress'], true),
      autoCompressThreshold: asInt(j['autoCompressThreshold'], 98).clamp(1, 100),
      autoTitle: asBool(j['autoTitle'], true),
      suggestions: asBool(j['suggestions'], true),
      favoriteModelIds: asList(j['favoriteModelIds']).map((e) => e.toString()).toList(),
      searchServices: j['searchServices'] == null
          ? [SearchServiceConfig(type: SearchServiceType.bing)]
          : mapList(j['searchServices'], SearchServiceConfig.fromJson),
      searchServiceIndex: asInt(j['searchServiceIndex']),
      mcpServers: mcpServers,
      lorebooks: mapList(j['lorebooks'], Lorebook.fromJson),
      modes: j['modes'] == null ? defaultModes() : mapList(j['modes'], ModeInjection.fromJson),
      quickMessages: mapList(j['quickMessages'], QuickMessage.fromJson),
      customPromptTemplates: mapList(j['customPromptTemplates'], PromptTemplate.fromJson),
      chatFolders: mapList(j['chatFolders'], ChatFolder.fromJson),
      display: DisplaySettings.fromJson(asMap(j['display'])),
      tts: TtsSettings.fromJson(asMap(j['tts'])),
      webDav: WebDavConfig.fromJson(asMap(j['webDav'])),
      proxies: mapList(j['proxies'], ProxyConfig.fromJson),
      defaultProxyId: asStr(j['defaultProxyId']),
      userAgent: asStr(j['userAgent']),
      proxy: asStr(j['proxy']),
      autoRetry: asBool(j['autoRetry'], true),
      network: NetworkSettings.fromJson(asMap(j['network'])),
      translateTarget: asStr(j['translateTarget'], 'zh-CN'),
      onboarded: asBool(j['onboarded']),
      lastBackupAt: dateFromMsOrNull(j['lastBackupAt']),
      lastChatModelId: asStrOrNull(j['lastChatModelId']),
      lastReasoning: j['lastReasoning'] == null ? null : ReasoningLevel.fromName(j['lastReasoning']),
      work: WorkPreferences.fromJson(asMap(j['work'])),
    );
  }

  factory AppSettings.initial() => AppSettings.fromJson(const {});

  /// [withSecrets] = false omits API keys and passwords (e.g. for sharing).
  Map<String, dynamic> toJson({bool withSecrets = true}) => {
    'themeMode': themeMode.name,
    'language': language.name,
    'accentIndex': accentIndex,
    'providers': providers.map((e) => e.toJson(withSecrets: withSecrets)).toList(),
    'assistants': assistants.map((e) => e.toJson()).toList(),
    'currentAssistantId': currentAssistantId,
    'chatModelId': chatModelId,
    'titleModelId': titleModelId,
    'translateModelId': translateModelId,
    'suggestionModelId': suggestionModelId,
    'ocrModelId': ocrModelId,
    'imageModelId': imageModelId,
    'lastImageGenModelId': lastImageGenModelId,
    'lastImageGenSize': lastImageGenSize,
    'compressModelId': compressModelId,
    'titlePrompt': titlePrompt,
    'suggestionPrompt': suggestionPrompt,
    'translatePrompt': translatePrompt,
    'ocrPrompt': ocrPrompt,
    'compressPrompt': compressPrompt,
    'autoCompress': autoCompress,
    'autoCompressThreshold': autoCompressThreshold,
    'autoTitle': autoTitle,
    'suggestions': suggestions,
    'favoriteModelIds': favoriteModelIds,
    'searchServices': searchServices.map((e) => withSecrets ? e.toJson() : e.copyWith(apiKey: '').toJson()).toList(),
    'searchServiceIndex': searchServiceIndex,
    'mcpServers': mcpServers.map((e) => withSecrets ? e.toJson() : e.copyWith(headers: const {}).toJson()).toList(),
    _mcpLinkedKey: true,
    'lorebooks': lorebooks.map((e) => e.toJson()).toList(),
    'modes': modes.map((e) => e.toJson()).toList(),
    'quickMessages': quickMessages.map((e) => e.toJson()).toList(),
    'customPromptTemplates': customPromptTemplates.map((e) => e.toJson()).toList(),
    'chatFolders': chatFolders.map((e) => e.toJson()).toList(),
    'display': display.toJson(),
    'tts': tts.toJson(),
    'webDav': withSecrets ? webDav.toJson() : webDav.copyWith(password: '').toJson(),
    'proxies': proxies.map((e) => e.toJson(withSecrets: withSecrets)).toList(),
    'defaultProxyId': defaultProxyId,
    'userAgent': userAgent,
    'proxy': withSecrets ? proxy : '',
    'autoRetry': autoRetry,
    'network': network.toJson(),
    'translateTarget': translateTarget,
    'onboarded': onboarded,
    'lastBackupAt': lastBackupAt?.millisecondsSinceEpoch,
    'lastChatModelId': lastChatModelId,
    'lastReasoning': lastReasoning?.name,
    'work': work.toJson(withSecrets: withSecrets),
  };
}

const _keep = Object();

/// Written by 1.5.0+. Older settings get [linkOrphanMcpServers] applied once.
const _mcpLinkedKey = 'mcpLinked';

/// Before 1.5.0 an MCP server reached the model only after it was also ticked
/// on an assistant, so a server that was enabled and connected could still be
/// invisible to every chat. Attach such servers to the current assistant.
List<Assistant> linkOrphanMcpServers(List<Assistant> assistants, List<McpServerConfig> servers, String currentId) {
  final used = {for (final a in assistants) ...a.mcpServerIds};
  final orphans = [
    for (final s in servers)
      if (s.enabled && !used.contains(s.id)) s.id,
  ];
  if (orphans.isEmpty) return assistants;
  return [
    for (final a in assistants) a.id == currentId ? a.copyWith(mcpServerIds: {...a.mcpServerIds, ...orphans}) : a,
  ];
}
