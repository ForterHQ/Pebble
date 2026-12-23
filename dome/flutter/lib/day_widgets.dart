import 'package:material_ui/material_ui.dart';

import 'day_planning.dart';

class DayChoice extends StatelessWidget {
  const DayChoice(
    this.title,
    this.value,
    this.choices,
    this.onChanged, {
    super.key,
  });
  final String title, value;
  final Map<String, String> choices;
  final ValueChanged<String>? onChanged;
  @override
  Widget build(BuildContext context) => DropdownButtonFormField<String>(
    key: ValueKey('$title:$value'),
    initialValue: choices.containsKey(value) ? value : choices.keys.first,
    decoration: InputDecoration(labelText: title),
    items: [
      for (final entry in choices.entries)
        DropdownMenuItem(value: entry.key, child: Text(entry.value)),
    ],
    onChanged: onChanged == null
        ? null
        : (next) {
            if (next != null) onChanged!(next);
          },
  );
}

Color dayColor(String value, Color fallback) {
  if (RegExp(r'^#[a-fA-F0-9]{6}$').hasMatch(value)) {
    return Color(0xff000000 | int.parse(value.substring(1), radix: 16));
  }
  return switch (value) {
    'blue' => Colors.blue,
    'green' => Colors.green,
    'orange' => Colors.orange,
    'pink' => Colors.pink,
    'purple' => Colors.purple,
    'red' => Colors.red,
    _ => fallback,
  };
}

bool validColor(String value) =>
    presetColors.containsKey(value) ||
    RegExp(r'^#[a-fA-F0-9]{6}$').hasMatch(value);

Future<bool> confirmDayAction(
  BuildContext context,
  String title,
  String text,
  String action,
) async =>
    await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(title),
        content: Text(text),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: Text(action),
          ),
        ],
      ),
    ) ??
    false;

void showDayError(BuildContext context, Object error) =>
    ScaffoldMessenger.of(context)
        .showSnackBar(SnackBar(content: Text(error.toString())));
