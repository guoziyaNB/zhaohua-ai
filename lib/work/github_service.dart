import 'dart:convert';

import 'package:http/http.dart' as http;

import '../core/net.dart';
import '../core/util.dart';
import 'work_models.dart';

/// Lightweight GitHub REST API client routed through [Net.sendRaw] so MewHub's
/// configured HTTP/HTTPS/SOCKS proxies apply transparently.
class GitHubService {
  const GitHubService({this.apiBase = 'https://api.github.com', this.timeout = const Duration(seconds: 20)});

  final String apiBase;
  final Duration timeout;

  /// Verifies a GitHub Personal Access Token and returns the authenticated user
  /// together with the token's granted OAuth scopes from `X-OAuth-Scopes`.
  Future<GitHubUser> verifyToken(String token) async {
    final cleanToken = token.trim();
    if (cleanToken.isEmpty) {
      throw ApiException('GitHub token must not be empty', status: 401);
    }
    final resp = await _send('GET', '/user', token: cleanToken);
    final rawScopes = resp.headers['x-oauth-scopes'] ?? '';
    final scopes = rawScopes.split(',').map((s) => s.trim()).where((s) => s.isNotEmpty).toList();
    return GitHubUser.fromJson(asMap(jsonDecode(resp.body)), scopes: scopes);
  }

  /// Lists repositories accessible to [token], or searches GitHub when [query] is set.
  Future<List<GitHubRepo>> listRepos(String token, {String? query, int page = 1, int perPage = 50}) async {
    final cleanToken = token.trim();
    if (cleanToken.isEmpty) {
      throw ApiException('GitHub token must not be empty', status: 401);
    }
    final safePage = page < 1 ? 1 : page;
    final safePerPage = perPage.clamp(1, 100);
    final trimmedQuery = query?.trim() ?? '';

    final http.Response resp;
    if (trimmedQuery.isNotEmpty) {
      resp = await _send(
        'GET',
        '/search/repositories',
        token: cleanToken,
        query: {'q': trimmedQuery, 'sort': 'updated', 'page': '$safePage', 'per_page': '$safePerPage'},
      );
      final map = asMap(jsonDecode(resp.body));
      return mapList(map['items'], GitHubRepo.fromJson);
    }

    resp = await _send(
      'GET',
      '/user/repos',
      token: cleanToken,
      query: {
        'sort': 'updated',
        'affiliation': 'owner,collaborator,organization_member',
        'page': '$safePage',
        'per_page': '$safePerPage',
      },
    );
    final decoded = jsonDecode(resp.body);
    return mapList(decoded, GitHubRepo.fromJson);
  }

  /// Lists branch names for [owner]/[repo].
  Future<List<String>> listBranches(String token, String owner, String repo) async {
    final cleanToken = token.trim();
    final safeOwner = Uri.encodeComponent(owner.trim());
    final safeRepo = Uri.encodeComponent(repo.trim());
    final resp = await _send(
      'GET',
      '/repos/$safeOwner/$safeRepo/branches',
      token: cleanToken,
      query: const {'per_page': '100'},
    );
    final list = asList(jsonDecode(resp.body));
    return list
        .whereType<Map<dynamic, dynamic>>()
        .map((e) => asStr(e['name']).trim())
        .where((e) => e.isNotEmpty)
        .toList();
  }

  /// Creates a GitHub Pull Request for [owner]/[repo].
  Future<WorkGitHubPrResult> createPullRequest({
    required String token,
    required String owner,
    required String repo,
    required String title,
    required String head,
    required String base,
    String body = '',
  }) async {
    final cleanToken = token.trim();
    if (cleanToken.isEmpty) {
      throw ApiException('GitHub token must not be empty', status: 401);
    }
    final safeOwner = Uri.encodeComponent(owner.trim());
    final safeRepo = Uri.encodeComponent(repo.trim());
    final resp = await _send(
      'POST',
      '/repos/$safeOwner/$safeRepo/pulls',
      token: cleanToken,
      body: {'title': title.trim(), 'head': head.trim(), 'base': base.trim(), 'body': body},
    );
    return WorkGitHubPrResult.fromJson(asMap(jsonDecode(resp.body)));
  }

  Future<http.Response> _send(
    String method,
    String path, {
    required String token,
    Map<String, String>? query,
    Map<String, dynamic>? body,
  }) async {
    final baseUri = Uri.parse(apiBase.replaceAll(RegExp(r'/+$'), ''));
    final cleanPath = path.startsWith('/') ? path : '/$path';
    final uri = baseUri.replace(
      path: '${baseUri.path}$cleanPath',
      queryParameters: query == null || query.isEmpty ? null : query,
    );
    final req = http.Request(method, uri)
      ..headers.addAll({
        'Accept': 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28',
        if (token.isNotEmpty) 'Authorization': 'Bearer $token',
        if (body != null) 'Content-Type': 'application/json',
      });
    if (body != null) {
      req.bodyBytes = utf8.encode(jsonEncode(body));
    }

    final streamed = await Net.sendRaw(req, timeout: timeout);
    final resp = await http.Response.fromStream(streamed).timeout(timeout);
    if (resp.statusCode < 200 || resp.statusCode >= 300) {
      throw ApiException(
        extractErrorMessage(resp.body, resp.reasonPhrase),
        status: resp.statusCode,
        body: resp.body,
        retryAfter: parseRetryAfter(resp.headers['retry-after']),
      );
    }
    return resp;
  }
}
