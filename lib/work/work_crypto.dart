import 'dart:convert';
import 'dart:math';
import 'dart:typed_data';

import 'package:cryptography/cryptography.dart';

import '../core/net.dart';
import '../core/util.dart';

const _envelopeVersion = 1;
const _hkdfInfoPrefix = 'mewhub-e2ee-v1:';
const _aesGcmNonceLen = 12;
const _aesGcmMacLen = 16;

/// Device cryptographic identity generated on the mobile client for DPoP and E2EE.
class WorkDeviceKeys {
  const WorkDeviceKeys({
    required this.deviceId,
    required this.ed25519PrivB64,
    required this.ed25519PubB64,
    required this.x25519PrivB64,
    required this.x25519PubB64,
  });

  final String deviceId;
  final String ed25519PrivB64;
  final String ed25519PubB64;
  final String x25519PrivB64;
  final String x25519PubB64;
}

/// E2EE sync envelope wire format, byte-compatible with Go `vault.EnvelopeV1`.
class WorkEnvelopeV1 {
  const WorkEnvelopeV1({
    this.v = _envelopeVersion,
    required this.ephemeralPub,
    required this.nonce,
    required this.ciphertext,
    required this.aad,
    required this.deviceId,
    required this.sig,
  });

  final int v;
  final String ephemeralPub;
  final String nonce;
  final String ciphertext;
  final String aad;
  final String deviceId;
  final String sig;

  factory WorkEnvelopeV1.fromJson(Map<String, dynamic> j) => WorkEnvelopeV1(
    v: asInt(j['v'], _envelopeVersion),
    ephemeralPub: asStr(j['ephemeral_pub']),
    nonce: asStr(j['nonce']),
    ciphertext: asStr(j['ciphertext']),
    aad: asStr(j['aad']),
    deviceId: asStr(j['device_id']),
    sig: asStr(j['sig']),
  );

  Map<String, dynamic> toJson() => {
    'v': v,
    'ephemeral_pub': ephemeralPub,
    'nonce': nonce,
    'ciphertext': ciphertext,
    'aad': aad,
    'device_id': deviceId,
    'sig': sig,
  };
}

/// Reachable endpoint included in a `mewhub://pair/v1` QR payload.
class WorkPairEndpoint {
  const WorkPairEndpoint({required this.type, required this.url});

  final String type;
  final String url;

  factory WorkPairEndpoint.fromJson(Map<String, dynamic> j) =>
      WorkPairEndpoint(type: asStr(j['type'], 'public'), url: asStr(j['url']));

  Map<String, dynamic> toJson() => {'type': type, 'url': url};
}

/// Decoded payload of a `mewhub://pair/v1?d=...` pairing URI.
class WorkPairPayload {
  const WorkPairPayload({
    this.v = 1,
    this.nodeId = '',
    this.nodeName = '',
    this.address = '',
    this.port = 8443,
    this.useTls = true,
    this.endpoints = const [],
    this.certPin = '',
    this.certPinShort = '',
    this.e2eePub = '',
    this.accessSecret = '',
    this.agentKind = '',
    this.engineId = '',
  });

  final int v;
  final String nodeId;
  final String nodeName;
  final String address;
  final int port;
  final bool useTls;
  final List<WorkPairEndpoint> endpoints;
  final String certPin;
  final String certPinShort;
  final String e2eePub;
  final String accessSecret;
  final String agentKind;
  final String engineId;

  /// Resolved host/address suitable for auto-filling the Add Node form.
  String get resolvedAddress {
    if (address.trim().isNotEmpty) return address.trim();
    if (endpoints.isNotEmpty) {
      final parsed = Uri.tryParse(endpoints.first.url);
      if (parsed != null && parsed.host.isNotEmpty) return parsed.host;
      return endpoints.first.url;
    }
    return '';
  }

  /// Resolved port suitable for auto-filling the Add Node form.
  int get resolvedPort {
    if (address.trim().isNotEmpty && port > 0) return port;
    if (endpoints.isNotEmpty) {
      final parsed = Uri.tryParse(endpoints.first.url);
      if (parsed != null) {
        if (parsed.hasPort) return parsed.port;
        return parsed.scheme == 'http' ? 80 : 443;
      }
    }
    return port > 0 ? port : 8443;
  }

  /// Resolved TLS flag.
  bool get resolvedUseTls {
    if (address.trim().isNotEmpty) return useTls;
    if (endpoints.isNotEmpty) {
      final parsed = Uri.tryParse(endpoints.first.url);
      if (parsed != null && parsed.scheme.isNotEmpty) return parsed.scheme == 'https';
    }
    return useTls;
  }

  /// Resolved coding engine ID (`'claude-code'`, `'opencode'`, or `'codex-appserver'`).
  String get resolvedEngineId {
    final kind = agentKind.trim().toLowerCase();
    final engine = engineId.trim().toLowerCase();
    if (kind == 'claude' || kind == 'claude-code' || kind == 'claude_code' || kind == 'claudecode') {
      return 'claude-code';
    }
    if (kind == 'opencode' || kind == 'open-code' || kind == 'open_code' || kind == 'opencode-ai') {
      return 'opencode';
    }
    if (engine == 'claude-code' || engine == 'claude' || engine == 'claude_code') {
      return 'claude-code';
    }
    if (engine == 'opencode' || engine == 'open-code' || engine == 'open_code' || engine == 'opencode-ai') {
      return 'opencode';
    }
    if (kind.isEmpty && engine.isEmpty) {
      if (resolvedPort == 8445 || resolvedPort == 8446) {
        return 'claude-code';
      }
      if (resolvedPort == 8447 || resolvedPort == 8448) {
        return 'opencode';
      }
    }
    return 'codex-appserver';
  }

  /// Resolved deploy agent wire identifier (`'claude'`, `'opencode'`, or `'codex'`).
  String get resolvedAgentKind => switch (resolvedEngineId) {
    'claude-code' => 'claude',
    'opencode' => 'opencode',
    _ => 'codex',
  };

  String get normalizedCertPin => normalizeSpkiPin(certPin);

  String get shortFingerprint => certPinShort.isNotEmpty ? certPinShort : formatShortFingerprint(certPin);

  factory WorkPairPayload.fromJson(Map<String, dynamic> j) => WorkPairPayload(
    v: asInt(j['v'], 1),
    nodeId: asStr(j['node_id']),
    nodeName: asStr(j['node_name']),
    address: asStr(j['address']),
    port: asInt(j['port'], 8443),
    useTls: asBool(j['use_tls'], true),
    endpoints: mapList(j['endpoints'], WorkPairEndpoint.fromJson),
    certPin: asStr(j['cert_pin']),
    certPinShort: asStr(j['cert_pin_short']),
    e2eePub: asStr(j['e2ee_pub']),
    accessSecret: asStr(j['access_secret'] ?? j['pair_token']),
    agentKind: asStr(j['agent_kind'] ?? j['agentKind']),
    engineId: asStr(j['engine_id'] ?? j['engineId']),
  );

  Map<String, dynamic> toJson() => {
    'v': v,
    'node_id': nodeId,
    'node_name': nodeName,
    if (address.isNotEmpty) 'address': address,
    if (port > 0) 'port': port,
    'use_tls': useTls,
    if (endpoints.isNotEmpty) 'endpoints': endpoints.map((e) => e.toJson()).toList(),
    if (certPin.isNotEmpty) 'cert_pin': certPin,
    if (certPinShort.isNotEmpty) 'cert_pin_short': certPinShort,
    'e2ee_pub': e2eePub,
    if (accessSecret.isNotEmpty) 'access_secret': accessSecret,
    if (agentKind.isNotEmpty) 'agent_kind': agentKind,
    if (engineId.isNotEmpty) 'engine_id': engineId,
  };
}

/// Encodes [bytes] using RFC 4648 base64url without `=` padding (matching Go `base64.RawURLEncoding`).
String encodeBase64UrlNoPad(List<int> bytes) => base64UrlEncode(bytes).replaceAll('=', '');

/// Decodes standard or URL-safe base64 with or without `=` padding.
Uint8List decodeBase64Flex(String raw) {
  final trimmed = raw.trim();
  if (trimmed.isEmpty) throw const FormatException('Empty base64 string');
  final normalized = trimmed.replaceAll('-', '+').replaceAll('_', '/');
  final mod = normalized.length % 4;
  final padded = mod == 0 ? normalized : normalized.padRight(normalized.length + (4 - mod), '=');
  return Uint8List.fromList(base64Decode(padded));
}

/// Decodes key material while stripping an optional algorithm prefix such as `ed25519:` or `x25519:`.
Uint8List decodeKeyMaterial(String raw, {String? optionalPrefix}) {
  var value = raw.trim();
  if (optionalPrefix != null && value.startsWith(optionalPrefix)) {
    value = value.substring(optionalPrefix.length);
  }
  return decodeBase64Flex(value);
}

/// Computes a lowercase hex SHA-256 digest synchronously.
String sha256HexSync(List<int> data) {
  final bytes = Sha256().toSync().hashSync(data).bytes;
  final out = StringBuffer();
  for (final b in bytes) {
    out.write(b.toRadixString(16).padLeft(2, '0'));
  }
  return out.toString();
}

/// Generates an RFC 9562 time-ordered UUIDv7 string for idempotent `client_msg_id` tracking.
String newUuidV7({DateTime? now}) {
  final tsMs = (now ?? DateTime.now().toUtc()).millisecondsSinceEpoch;
  final rng = Random.secure();
  final bytes = Uint8List(16);
  // 48-bit big-endian unix timestamp in milliseconds.
  bytes[0] = (tsMs >> 40) & 0xff;
  bytes[1] = (tsMs >> 32) & 0xff;
  bytes[2] = (tsMs >> 24) & 0xff;
  bytes[3] = (tsMs >> 16) & 0xff;
  bytes[4] = (tsMs >> 8) & 0xff;
  bytes[5] = tsMs & 0xff;
  for (var i = 6; i < 16; i++) {
    bytes[i] = rng.nextInt(256);
  }
  // Version 7 (0111) and RFC 4122 variant (10xx).
  bytes[6] = (bytes[6] & 0x0f) | 0x70;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;

  String hex(int start, int end) {
    final buf = StringBuffer();
    for (var i = start; i < end; i++) {
      buf.write(bytes[i].toRadixString(16).padLeft(2, '0'));
    }
    return buf.toString();
  }

  return '${hex(0, 4)}-${hex(4, 6)}-${hex(6, 8)}-${hex(8, 10)}-${hex(10, 16)}';
}

/// Generates fresh Ed25519 (identity/DPoP) and X25519 (E2EE) key pairs for this device.
Future<WorkDeviceKeys> generateDeviceKeys({String? deviceId}) async {
  final edAlgo = Ed25519();
  final xAlgo = X25519();

  final edPair = await edAlgo.newKeyPair();
  final edPriv = await edPair.extractPrivateKeyBytes();
  final edPub = (await edPair.extractPublicKey()).bytes;

  final xPair = await xAlgo.newKeyPair();
  final xPriv = await xPair.extractPrivateKeyBytes();
  final xPub = (await xPair.extractPublicKey()).bytes;

  return WorkDeviceKeys(
    deviceId: (deviceId != null && deviceId.trim().isNotEmpty) ? deviceId.trim() : 'dev_${newUuidV7()}',
    ed25519PrivB64: encodeBase64UrlNoPad(edPriv),
    ed25519PubB64: encodeBase64UrlNoPad(edPub),
    x25519PrivB64: encodeBase64UrlNoPad(xPriv),
    x25519PubB64: encodeBase64UrlNoPad(xPub),
  );
}

/// Encrypts [plaintext] into an authenticated [WorkEnvelopeV1] byte-compatible
/// with Go `vault.SealEnvelope`.
///
/// Protocol:
/// 1. Generate ephemeral X25519 key pair.
/// 2. Compute shared secret with `recipientX25519PubB64`.
/// 3. Derive 32-byte key via HKDF-SHA256 with empty/zero salt and
///    `info = "mewhub-e2ee-v1:$aad"`.
/// 4. Encrypt via AES-256-GCM (12-byte nonce, AAD = UTF-8 `aad`, ciphertext || 16-byte tag).
/// 5. Sign `sha256(ephemeral_pub || nonce || ciphertext || aad)` with Ed25519.
Future<WorkEnvelopeV1> sealEnvelope(
  List<int> plaintext,
  String aad,
  String deviceId,
  String recipientX25519PubB64,
  String senderEd25519PrivB64,
) async {
  final recipientPubBytes = decodeKeyMaterial(recipientX25519PubB64, optionalPrefix: 'x25519:');
  if (recipientPubBytes.length != 32) {
    throw ArgumentError('Invalid recipient X25519 public key length: ${recipientPubBytes.length}');
  }

  final senderSeed = _normalizeEd25519Seed(decodeKeyMaterial(senderEd25519PrivB64, optionalPrefix: 'ed25519:'));
  final xAlgo = X25519();
  final ephPair = await xAlgo.newKeyPair();
  final ephPubBytes = (await ephPair.extractPublicKey()).bytes;

  final sharedSecret = await xAlgo.sharedSecretKey(
    keyPair: ephPair,
    remotePublicKey: SimplePublicKey(recipientPubBytes, type: KeyPairType.x25519),
  );
  final symKey = await _deriveEnvelopeKey(sharedSecret, aad);

  final nonce = _randomBytes(_aesGcmNonceLen);
  final aesGcm = AesGcm.with256bits();
  final box = await aesGcm.encrypt(plaintext, secretKey: symKey, nonce: nonce, aad: utf8.encode(aad));
  final combinedCiphertext = Uint8List(box.cipherText.length + box.mac.bytes.length)
    ..setAll(0, box.cipherText)
    ..setAll(box.cipherText.length, box.mac.bytes);

  final ephPubB64 = encodeBase64UrlNoPad(ephPubBytes);
  final nonceB64 = encodeBase64UrlNoPad(nonce);
  final ciphertextB64 = encodeBase64UrlNoPad(combinedCiphertext);

  final digest = _envelopeSignDigest(ephPubB64, nonceB64, ciphertextB64, aad);
  final edAlgo = Ed25519();
  final edPair = await edAlgo.newKeyPairFromSeed(senderSeed);
  final signature = await edAlgo.sign(digest, keyPair: edPair);

  return WorkEnvelopeV1(
    v: _envelopeVersion,
    ephemeralPub: ephPubB64,
    nonce: nonceB64,
    ciphertext: ciphertextB64,
    aad: aad,
    deviceId: deviceId,
    sig: encodeBase64UrlNoPad(signature.bytes),
  );
}

/// Verifies the Ed25519 signature and decrypts [envelope], byte-compatible with
/// Go `vault.OpenEnvelope`.
Future<Uint8List> openEnvelope(
  WorkEnvelopeV1 envelope,
  String recipientX25519PrivB64,
  String senderEd25519PubB64,
) async {
  if (envelope.v != _envelopeVersion) {
    throw FormatException('Unsupported envelope version: ${envelope.v}');
  }

  final senderPubBytes = decodeKeyMaterial(senderEd25519PubB64, optionalPrefix: 'ed25519:');
  if (senderPubBytes.length != 32) {
    throw ArgumentError('Invalid sender Ed25519 public key length: ${senderPubBytes.length}');
  }

  final sigBytes = decodeBase64Flex(envelope.sig);
  if (sigBytes.length != 64) {
    throw const FormatException('Invalid Ed25519 signature length');
  }

  final digest = _envelopeSignDigest(envelope.ephemeralPub, envelope.nonce, envelope.ciphertext, envelope.aad);
  final edAlgo = Ed25519();
  final valid = await edAlgo.verify(
    digest,
    signature: Signature(sigBytes, publicKey: SimplePublicKey(senderPubBytes, type: KeyPairType.ed25519)),
  );
  if (!valid) {
    throw const FormatException('Envelope Ed25519 signature verification failed');
  }

  final recipientPrivBytes = decodeKeyMaterial(recipientX25519PrivB64, optionalPrefix: 'x25519:');
  if (recipientPrivBytes.length != 32) {
    throw ArgumentError('Invalid recipient X25519 private key length: ${recipientPrivBytes.length}');
  }

  final ephPubBytes = decodeBase64Flex(envelope.ephemeralPub);
  if (ephPubBytes.length != 32) {
    throw const FormatException('Invalid ephemeral X25519 public key length');
  }

  final nonce = decodeBase64Flex(envelope.nonce);
  if (nonce.length != _aesGcmNonceLen) {
    throw FormatException('Invalid AES-GCM nonce length: ${nonce.length}');
  }

  final combined = decodeBase64Flex(envelope.ciphertext);
  if (combined.length < _aesGcmMacLen) {
    throw const FormatException('Ciphertext shorter than AES-GCM tag');
  }

  final xAlgo = X25519();
  final recipientPair = await xAlgo.newKeyPairFromSeed(recipientPrivBytes);
  final sharedSecret = await xAlgo.sharedSecretKey(
    keyPair: recipientPair,
    remotePublicKey: SimplePublicKey(ephPubBytes, type: KeyPairType.x25519),
  );
  final symKey = await _deriveEnvelopeKey(sharedSecret, envelope.aad);

  final cipherBody = combined.sublist(0, combined.length - _aesGcmMacLen);
  final macBytes = combined.sublist(combined.length - _aesGcmMacLen);
  final aesGcm = AesGcm.with256bits();
  final plaintext = await aesGcm.decrypt(
    SecretBox(cipherBody, nonce: nonce, mac: Mac(macBytes)),
    secretKey: symKey,
    aad: utf8.encode(envelope.aad),
  );
  return Uint8List.fromList(plaintext);
}

/// Builds the `X-MewHub-DPoP` base64url JSON proof header, matching Go `auth.VerifyDPoPHeader`.
///
/// Signs `METHOD\npath\nts\nnonce` (Unix timestamp in seconds) using Ed25519.
Future<String> buildDpopHeader(
  String deviceId,
  String ed25519PrivB64,
  String method,
  String path, {
  int? timestampSeconds,
  String? nonce,
}) async {
  final upperMethod = method.trim().toUpperCase();
  final normalizedPath = path.trim();
  final ts = timestampSeconds ?? (DateTime.now().toUtc().millisecondsSinceEpoch ~/ 1000);
  final proofNonce = (nonce != null && nonce.isNotEmpty) ? nonce : encodeBase64UrlNoPad(_randomBytes(16));

  final signingInput = '$upperMethod\n$normalizedPath\n$ts\n$proofNonce';
  final seed = _normalizeEd25519Seed(decodeKeyMaterial(ed25519PrivB64, optionalPrefix: 'ed25519:'));
  final edAlgo = Ed25519();
  final keyPair = await edAlgo.newKeyPairFromSeed(seed);
  final signature = await edAlgo.sign(utf8.encode(signingInput), keyPair: keyPair);

  final proof = <String, dynamic>{
    'device_id': deviceId,
    'ts': ts,
    'nonce': proofNonce,
    'method': upperMethod,
    'path': normalizedPath,
    'sig': encodeBase64UrlNoPad(signature.bytes),
  };
  return encodeBase64UrlNoPad(utf8.encode(jsonEncode(proof)));
}

/// Parses a `mewhub://pair/v1?d=<base64url-json>` URI into [WorkPairPayload].
WorkPairPayload parsePairUri(String raw) {
  final uri = Uri.tryParse(raw.trim());
  if (uri == null || uri.scheme != 'mewhub' || uri.host != 'pair') {
    throw FormatException('Unsupported MewHub pairing URI: $raw');
  }
  final encoded = uri.queryParameters['d'] ?? '';
  if (encoded.isEmpty) {
    throw const FormatException('Missing d parameter in pairing URI');
  }
  final decoded = utf8.decode(decodeBase64Flex(encoded));
  final parsed = jsonDecode(decoded);
  if (parsed is! Map) {
    throw const FormatException('Pairing payload must be a JSON object');
  }
  return WorkPairPayload.fromJson(asMap(parsed));
}

/// Encodes a [WorkPairPayload] into `mewhub://pair/v1?d=<base64url-json>`.
String buildPairUri(WorkPairPayload payload) {
  final encoded = encodeBase64UrlNoPad(utf8.encode(jsonEncode(payload.toJson())));
  return 'mewhub://pair/v1?d=$encoded';
}

Future<SecretKey> _deriveEnvelopeKey(SecretKey sharedSecret, String aad) async {
  final hkdf = Hkdf(hmac: Hmac.sha256(), outputLength: 32);
  return hkdf.deriveKey(secretKey: sharedSecret, nonce: const <int>[], info: utf8.encode('$_hkdfInfoPrefix$aad'));
}

List<int> _envelopeSignDigest(String ephemeralPub, String nonce, String ciphertext, String aad) {
  final payload = utf8.encode('$ephemeralPub$nonce$ciphertext$aad');
  return Sha256().toSync().hashSync(payload).bytes;
}

Uint8List _normalizeEd25519Seed(Uint8List raw) {
  if (raw.length == 32) return raw;
  if (raw.length == 64) return Uint8List.sublistView(raw, 0, 32);
  throw ArgumentError('Invalid Ed25519 private key length: ${raw.length} (expected 32-byte seed or 64-byte key)');
}

Uint8List _randomBytes(int length) {
  final rng = Random.secure();
  final out = Uint8List(length);
  for (var i = 0; i < length; i++) {
    out[i] = rng.nextInt(256);
  }
  return out;
}
