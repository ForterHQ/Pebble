import 'dart:convert';
import 'dart:typed_data';

import 'package:dart_zstd/dart_zstd.dart';

import 'core.dart';

const ndjsonContentType = 'application/x-ndjson';
const bsonContentType = 'application/vnd.pebble.bson-stream';
const _frameLimit = 32 << 20;

Stream<List<int>> zstdStream(Stream<List<int>> source) async* {
  final decoder = ZstdStreamDecompressor();
  try {
    decoder.setParameter(ZstdDecompressionParameter.windowLogMax, 26);
    await for (final bytes in source) {
      // Bound the compressed input to each decoder call and yield before reading more.
      for (var offset = 0; offset < bytes.length; offset += 4096) {
        final output = <Uint8List>[];
        decoder.add(
          bytes.sublist(offset, (offset + 4096).clamp(0, bytes.length)),
          output.add,
        );
        for (final block in output) {
          yield block;
        }
      }
    }
    decoder.finish();
  } finally {
    decoder.close();
  }
}

Stream<Json> ndjsonFrames(Stream<List<int>> source) async* {
  final buffer = BytesBuilder(copy: false);
  await for (final chunk in source) {
    var start = 0;
    for (var i = 0; i < chunk.length; i++) {
      if (chunk[i] != 10) continue;
      if (buffer.length + i - start > _frameLimit)
        throw const FormatException('Sync frame too large');
      buffer.add(chunk.sublist(start, i));
      final bytes = buffer.takeBytes();
      if (bytes.isNotEmpty) yield decodeObject(bytes);
      start = i + 1;
    }
    if (buffer.length + chunk.length - start > _frameLimit) {
      throw const FormatException('Sync frame too large');
    }
    buffer.add(chunk.sublist(start));
  }
  if (buffer.isNotEmpty)
    throw const FormatException('Interrupted NDJSON sync frame');
}

Stream<Json> bsonFrames(Stream<List<int>> source) async* {
  final buffer = BytesBuilder(copy: false);
  final prefix = ByteData(4);
  int? size;
  await for (final chunk in source) {
    var offset = 0;
    while (offset < chunk.length) {
      final needed = (size ?? 4) - buffer.length;
      final take = needed < chunk.length - offset
          ? needed
          : chunk.length - offset;
      buffer.add(chunk.sublist(offset, offset + take));
      offset += take;
      if (size == null && buffer.length == 4) {
        final bytes = buffer.toBytes();
        for (var i = 0; i < 4; i++) {
          prefix.setUint8(i, bytes[i]);
        }
        size = prefix.getUint32(0, Endian.little);
        if (size < 5 || size > _frameLimit)
          throw const FormatException('Invalid sync BSON document length');
      }
      if (size != null && buffer.length == size) {
        yield _Bson(buffer.takeBytes()).document();
        size = null;
      }
    }
  }
  if (buffer.isNotEmpty)
    throw const FormatException('Interrupted BSON sync frame');
}

/// Subset emitted for Pebble's JSON-compatible sync envelopes.
class _Bson {
  _Bson(Uint8List bytes) : data = ByteData.sublistView(bytes), bytes = bytes;
  final ByteData data;
  final Uint8List bytes;
  int offset = 0;

  void _need(int count, int end) {
    if (count < 0 || offset + count > end || end > bytes.length) {
      throw const FormatException('Truncated BSON value');
    }
  }

  int _int32(int end) {
    _need(4, end);
    final value = data.getInt32(offset, Endian.little);
    offset += 4;
    return value;
  }

  String _string(int end, {bool cString = false}) {
    if (cString) {
      final start = offset;
      while (offset < end && bytes[offset] != 0) {
        offset++;
      }
      _need(1, end);
      return utf8.decode(Uint8List.sublistView(bytes, start, offset++));
    }
    final length = _int32(end);
    _need(length, end);
    if (length < 1 || bytes[offset + length - 1] != 0)
      throw const FormatException('Invalid BSON string');
    final result = utf8.decode(
      Uint8List.sublistView(bytes, offset, offset + length - 1),
    );
    offset += length;
    return result;
  }

  Json document([int? parent, int depth = 0]) {
    if (depth > 64) throw const FormatException('BSON nesting limit exceeded');
    final start = offset;
    final size = _int32(parent ?? bytes.length);
    final end = start + size;
    if (size < 5 || end > (parent ?? bytes.length) || bytes[end - 1] != 0) {
      throw const FormatException('Invalid BSON document');
    }
    final output = <String, Object?>{};
    while (offset < end - 1) {
      final kind = bytes[offset++];
      final key = _string(end - 1, cString: true);
      if (output.containsKey(key))
        throw const FormatException('Duplicate BSON field');
      output[key] = _value(kind, end - 1, depth + 1);
    }
    offset++;
    return output;
  }

  Object? _value(int kind, int end, int depth) {
    switch (kind) {
      case 1:
        _need(8, end);
        final value = data.getFloat64(offset, Endian.little);
        offset += 8;
        return value;
      case 2:
        return _string(end);
      case 3:
        return document(end, depth);
      case 4:
        final values = document(end, depth);
        return List.generate(values.length, (i) {
          if (!values.containsKey('$i'))
            throw const FormatException('Invalid BSON array index');
          return values['$i'];
        });
      case 8:
        _need(1, end);
        final value = bytes[offset++];
        if (value > 1) throw const FormatException('Invalid BSON boolean');
        return value == 1;
      case 10:
        return null;
      case 16:
        return _int32(end);
      case 18:
        _need(8, end);
        final value = data.getInt64(offset, Endian.little);
        offset += 8;
        return value;
      default:
        throw FormatException('Unsupported sync BSON value $kind');
    }
  }
}
