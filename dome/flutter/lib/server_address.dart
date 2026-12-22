import 'dart:io';

import 'package:material_ui/material_ui.dart';
import 'package:path_provider/path_provider.dart';

Uri parseServerAddress(String input, {required bool allowHttp}) {
  final value = input.trim();
  final uri = Uri.tryParse(value);
  if (uri == null ||
      !uri.hasAuthority ||
      uri.host.isEmpty ||
      RegExp(r'^[^:]+://[^/]*@').hasMatch(value) ||
      uri.hasQuery ||
      uri.hasFragment ||
      uri.port < 1 ||
      uri.port > 65535 ||
      RegExp(r'\s').hasMatch(value) ||
      (uri.scheme != 'https' && !(allowHttp && uri.scheme == 'http'))) {
    throw FormatException(
      allowHttp
          ? '请输入完整的 HTTP 或 HTTPS 地址，例如 http://192.168.1.10:8090。'
          : '请通过 PEBBLE_URL 配置完整的 HTTPS 服务器地址。',
    );
  }
  return Uri.parse(uri.toString().replaceFirst(RegExp(r'/+$'), ''));
}

class ServerAddressStore {
  const ServerAddressStore({this.directory = getApplicationSupportDirectory});

  final Future<Directory> Function() directory;

  Future<File> _file() async => File(
    '${(await directory()).path}${Platform.pathSeparator}pebble-demo-endpoint',
  );

  Future<String?> read() async {
    final file = await _file();
    return await file.exists() ? file.readAsString() : null;
  }

  Future<void> save(Uri address) async {
    final file = await _file();
    final temporary = File('${file.path}.tmp');
    await temporary.writeAsString(address.toString(), flush: true);
    await temporary.rename(file.path);
  }

  Future<void> reset() async {
    final file = await _file();
    if (await file.exists()) await file.delete();
  }
}

class ServerAddressButton extends StatelessWidget {
  const ServerAddressButton({required this.onPressed, super.key});

  final VoidCallback onPressed;

  @override
  Widget build(BuildContext context) => IconButton(
    tooltip: '服务器地址',
    onPressed: onPressed,
    icon: const Icon(Icons.settings_outlined),
  );
}

class ServerAddressDialog extends StatefulWidget {
  const ServerAddressDialog({
    required this.current,
    required this.defaultAddress,
    required this.store,
    super.key,
  });

  final String current;
  final String defaultAddress;
  final ServerAddressStore store;

  @override
  State<ServerAddressDialog> createState() => _ServerAddressDialogState();
}

class _ServerAddressDialogState extends State<ServerAddressDialog> {
  late String _input = widget.current;
  String? _error;
  bool _saving = false;

  Future<void> _save({required bool reset}) async {
    if (_saving) return;
    final Uri address;
    try {
      address = parseServerAddress(
        reset ? widget.defaultAddress : _input,
        allowHttp: true,
      );
    } on FormatException catch (error) {
      setState(() => _error = error.message);
      return;
    }
    setState(() {
      _saving = true;
      _error = null;
    });
    try {
      if (reset) {
        await widget.store.reset();
      } else {
        await widget.store.save(address);
      }
      if (mounted) Navigator.of(context).pop(address);
    } on Exception {
      if (!mounted) return;
      setState(() {
        _saving = false;
        _error = '无法保存服务器地址，请重试。';
      });
    }
  }

  @override
  Widget build(BuildContext context) => PopScope(
    canPop: !_saving,
    child: AlertDialog(
      scrollable: true,
      title: const Text('服务器地址'),
      content: SizedBox(
        width: 400,
        child: TextFormField(
          initialValue: widget.current,
          enabled: !_saving,
          keyboardType: TextInputType.url,
          textInputAction: TextInputAction.done,
          autocorrect: false,
          onChanged: (value) {
            _input = value;
            if (_error != null) setState(() => _error = null);
          },
          onFieldSubmitted: (_) => _save(reset: false),
          decoration: InputDecoration(
            labelText: '测试服务地址',
            hintText: widget.defaultAddress,
            errorText: _error,
            errorMaxLines: 3,
          ),
        ),
      ),
      actions: [
        TextButton(
          onPressed: _saving ? null : () => _save(reset: true),
          child: const Text('恢复默认'),
        ),
        TextButton(
          onPressed: _saving ? null : () => Navigator.of(context).pop(),
          child: const Text('取消'),
        ),
        FilledButton(
          onPressed: _saving ? null : () => _save(reset: false),
          child: Text(_saving ? '保存中…' : '保存并切换'),
        ),
      ],
    ),
  );
}
