import 'package:flutter_test/flutter_test.dart';
import 'package:pebble/group_invitations.dart';

void main() {
  test('accepts only WithDay v1 user codes', () {
    expect(inviteUserFromCode('withday:invite:v1:user_12-a'), 'user_12-a');
    for (final invalid in [
      'https://example.test',
      'withday:invite:v2:user_12-a',
      'withday:invite:v1:',
      'withday:invite:v1:user/abc',
      'withday:invite:v1:user?access=x',
      'withday:invite:v1:user\n',
      'withday:invite:v1:${'a' * 81}',
    ]) {
      expect(inviteUserFromCode(invalid), isNull, reason: invalid);
    }
  });
}
