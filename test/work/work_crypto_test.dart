import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter_test/flutter_test.dart';
import 'package:mewhub/work/work_crypto.dart';

void main() {
  group('WorkCrypto', () {
    test('generateDeviceKeys creates valid 32-byte Ed25519 and X25519 keys', () async {
      final keys = await generateDeviceKeys();
      expect(keys.deviceId, startsWith('dev_'));
      expect(decodeBase64Flex(keys.ed25519PrivB64).length, 32);
      expect(decodeBase64Flex(keys.ed25519PubB64).length, 32);
      expect(decodeBase64Flex(keys.x25519PrivB64).length, 32);
      expect(decodeBase64Flex(keys.x25519PubB64).length, 32);
      // Unpadded base64url matches Go RawURLEncoding.
      expect(keys.ed25519PubB64.contains('='), isFalse);
      expect(keys.x25519PubB64.contains('='), isFalse);
    });

    test('sealEnvelope and openEnvelope round-trip and reject tampering', () async {
      final sender = await generateDeviceKeys(deviceId: 'dev-sender');
      final node = await generateDeviceKeys(deviceId: 'node-recipient');
      final plaintext = utf8.encode(
        jsonEncode({
          'entities': [
            {'entity_id': 'provider:p-openai', 'key': 'sk-secret'},
          ],
        }),
      );
      const aad = 'node-1:dev-sender:sync:v1';

      final env = await sealEnvelope(plaintext, aad, sender.deviceId, node.x25519PubB64, sender.ed25519PrivB64);

      expect(env.v, 1);
      expect(env.aad, aad);
      expect(env.deviceId, 'dev-sender');

      final decrypted = await openEnvelope(env, node.x25519PrivB64, sender.ed25519PubB64);
      expect(decrypted, equals(Uint8List.fromList(plaintext)));

      // Tampering with AAD fails signature check.
      final badAad = WorkEnvelopeV1(
        v: env.v,
        ephemeralPub: env.ephemeralPub,
        nonce: env.nonce,
        ciphertext: env.ciphertext,
        aad: 'node-1:dev-sender:tampered',
        deviceId: env.deviceId,
        sig: env.sig,
      );
      await expectLater(() => openEnvelope(badAad, node.x25519PrivB64, sender.ed25519PubB64), throwsFormatException);

      // Tampering with ciphertext fails verification.
      final ctBytes = decodeBase64Flex(env.ciphertext);
      ctBytes[0] ^= 0xff;
      final badCt = WorkEnvelopeV1(
        v: env.v,
        ephemeralPub: env.ephemeralPub,
        nonce: env.nonce,
        ciphertext: encodeBase64UrlNoPad(ctBytes),
        aad: env.aad,
        deviceId: env.deviceId,
        sig: env.sig,
      );
      await expectLater(() => openEnvelope(badCt, node.x25519PrivB64, sender.ed25519PubB64), throwsFormatException);

      // Wrong sender Ed25519 pubkey is rejected.
      await expectLater(() => openEnvelope(env, node.x25519PrivB64, node.ed25519PubB64), throwsFormatException);

      // Wrong recipient X25519 private key fails AES-GCM authentication.
      await expectLater(() => openEnvelope(env, sender.x25519PrivB64, sender.ed25519PubB64), throwsA(anything));
    });

    test('byte-for-byte interoperability with Go vault.SealEnvelope and auth.SignDPoPHeader', () async {
      // Golden vectors generated directly by Go 1.24 crypto/ecdh + crypto/hkdf +
      // crypto/aes + crypto/ed25519 matching server/internal/vault/envelope.go & auth/auth.go.
      const nodeXPriv = 'AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA';
      const devEdSeed = 'ZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1-f4CBgoM';
      const devEdPub = 'C7w0aldmfDgBIL2cf9flHSxf3-o3zS9b9AWyxr9vLXg';

      final goEnvelope = WorkEnvelopeV1.fromJson(const {
        'v': 1,
        'ephemeral_pub': 'TVuribBzPZ2Nzs8E8yHJC3Ybd2WmvbK92_rT56vfH2Y',
        'nonce': 'AQIDBAUGBwgJCgsM',
        'ciphertext': 'qhQRcbcw1rUbmMhqNGGLQu9gdIXvhQ-8CL2n6VShF9P1232dY3XA_LoRw8Sqli5-Izu7MhiRmIRG7w',
        'aad': 'node-1:dev-1:sync:v1',
        'device_id': 'dev-1',
        'sig': 'LuD1MnB6BrdKYkjUNQXy8Q6Ol1pS_oTKwK_fp289hHxyoAqMQZ3NHyNe5SOrearVVyC5pBVKJ84SWJmU5biFBw',
      });

      final plaintext = await openEnvelope(goEnvelope, nodeXPriv, devEdPub);
      expect(utf8.decode(plaintext), '{"hello":"from-go","secret":"sk-test-123"}');

      final dartDpop = await buildDpopHeader(
        'dev-1',
        devEdSeed,
        'post',
        '/api/v1/sync/snapshot',
        timestampSeconds: 1766755200,
        nonce: 'nonce-go-123',
      );
      final dartProof = jsonDecode(utf8.decode(decodeBase64Flex(dartDpop))) as Map<String, dynamic>;
      final goDpop =
          'eyJkZXZpY2VfaWQiOiJkZXYtMSIsIm1ldGhvZCI6IlBPU1QiLCJub25jZSI6Im5vbmNlLWdvLTEyMyIsInBhdGgiOiIvYXBpL3YxL3N5bmMvc25hcHNob3QiLCJzaWciOiJhWkJmWkd2Zy1WaUxQajdUc0ZjOFQ1ZFowZkxRM09Ea25lZVZ6ZHVTeWNlVVFwem1SeEc5cnFGZF8tTU96SnVobGZEVGVfS3ltNUtucUhtbTVqVG5DUSIsInRzIjoxNzY2NzU1MjAwfQ';
      final goProof = jsonDecode(utf8.decode(decodeBase64Flex(goDpop))) as Map<String, dynamic>;

      expect(dartProof['device_id'], goProof['device_id']);
      expect(dartProof['method'], 'POST');
      expect(dartProof['path'], '/api/v1/sync/snapshot');
      expect(dartProof['ts'], 1766755200);
      expect(dartProof['nonce'], 'nonce-go-123');
      // Ed25519 signatures are deterministic, so the signature must match byte-for-byte!
      expect(dartProof['sig'], goProof['sig']);
    });

    test('parsePairUri and buildPairUri round-trip and resolve endpoints', () {
      const payload = WorkPairPayload(
        v: 1,
        nodeId: 'node-nas-1',
        nodeName: 'Home NAS',
        address: '192.168.1.50',
        port: 8443,
        useTls: true,
        endpoints: [WorkPairEndpoint(type: 'lan', url: 'https://192.168.1.50:8443')],
        certPin: 'sha256/tXavlf1T03xvjLqPSf052CXT1OT4rg9GXUsdm0-srdM',
        e2eePub: 'x25519:B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw',
        accessSecret: 'mew_live_secret_token',
      );
      final uri = buildPairUri(payload);
      expect(uri, startsWith('mewhub://pair/v1?d='));

      final parsed = parsePairUri(uri);
      expect(parsed.nodeId, 'node-nas-1');
      expect(parsed.nodeName, 'Home NAS');
      expect(parsed.resolvedAddress, '192.168.1.50');
      expect(parsed.resolvedPort, 8443);
      expect(parsed.resolvedUseTls, isTrue);
      expect(parsed.normalizedCertPin, 'tXavlf1T03xvjLqPSf052CXT1OT4rg9GXUsdm0-srdM');
      expect(parsed.shortFingerprint, 'B576-AF95-FD53-D37C');
      expect(parsed.accessSecret, 'mew_live_secret_token');

      expect(() => parsePairUri('https://example.com/pair'), throwsFormatException);
      expect(() => parsePairUri('mewhub://pair/v1'), throwsFormatException);
    });

    test('newUuidV7 generates valid time-ordered RFC 9562 v7 UUIDs', () {
      final t1 = DateTime.utc(2026, 12, 26, 12, 0, 0);
      final t2 = DateTime.utc(2026, 12, 26, 12, 0, 1);
      final a = newUuidV7(now: t1);
      final b = newUuidV7(now: t2);
      final uuidV7Regex = RegExp(r'^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$');
      expect(uuidV7Regex.hasMatch(a), isTrue);
      expect(uuidV7Regex.hasMatch(b), isTrue);
      expect(a.compareTo(b), lessThan(0));
    });
  });
}
