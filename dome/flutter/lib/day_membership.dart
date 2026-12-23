import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:in_app_purchase/in_app_purchase.dart';
import 'package:material_ui/material_ui.dart';
import 'package:url_launcher/url_launcher.dart';

class DayMembership extends ChangeNotifier {
  static const _ios = String.fromEnvironment('WITHDAY_IOS_SUBSCRIPTIONS');
  static const _android = String.fromEnvironment(
    'WITHDAY_ANDROID_SUBSCRIPTIONS',
  );
  final _ids = (defaultTargetPlatform == TargetPlatform.iOS ? _ios : _android)
      .split(',')
      .map((id) => id.trim())
      .where((id) => id.isNotEmpty)
      .toSet();
  bool get configured =>
      _ids.isNotEmpty &&
      !kIsWeb &&
      const {
        TargetPlatform.iOS,
        TargetPlatform.android,
      }.contains(defaultTargetPlatform);
  InAppPurchase get _store => InAppPurchase.instance;
  StreamSubscription<List<PurchaseDetails>>? _events;
  List<ProductDetails> products = const [];
  bool active = false, busy = false, _disposed = false;
  String? message;

  void start() {
    if (!configured || _events != null) return;
    _events = _store.purchaseStream.listen(
      (event) => unawaited(_onPurchases(event)),
      onError: (Object error) {
        busy = false;
        message = error.toString();
        if (!_disposed) notifyListeners();
      },
    );
  }

  Future<void> load() async {
    start();
    await _run(() async {
      if (!await _store.isAvailable()) {
        message = '此设备无法连接测试商店。';
        return;
      }
      final response = await _store.queryProductDetails(_ids);
      products = response.productDetails;
      message = response.error?.message;
    });
  }

  Future<void> purchase(ProductDetails product) => _run(() async {
    if (!await _store.buyNonConsumable(
      purchaseParam: PurchaseParam(productDetails: product),
    )) {
      message = '商店没有打开购买界面。';
    }
  });

  Future<void> restore({bool explicit = true}) async {
    if (!configured) return;
    start();
    await _run(() async {
      if (!await _store.isAvailable()) return;
      active = false;
      if (explicit) message = '已向商店请求恢复，请等待购买状态更新。';
      await _store.restorePurchases();
    });
  }

  Future<void> _onPurchases(List<PurchaseDetails> event) async {
    // Only purchase events from the platform store are accepted. Entitlements
    // are local to the store account in this Development-only app.
    for (final item in event) {
      if (!_ids.contains(item.productID)) continue;
      switch (item.status) {
        case PurchaseStatus.purchased:
        case PurchaseStatus.restored:
          if (item.verificationData.serverVerificationData.isEmpty) {
            message = '商店没有返回可用凭证。';
            continue;
          }
          try {
            if (item.pendingCompletePurchase) {
              await _store.completePurchase(item);
            }
            active = true;
            message = '会员已生效。';
          } catch (error) {
            message = '商店尚未确认购买：$error';
          }
        case PurchaseStatus.pending:
          message = '购买正在等待批准。';
        case PurchaseStatus.error:
          message = item.error?.message ?? '购买未完成。';
        case PurchaseStatus.canceled:
          message = null;
      }
    }
    if (!_disposed) notifyListeners();
  }

  Future<void> _run(Future<void> Function() action) async {
    if (!configured || busy || _disposed) return;
    busy = true;
    notifyListeners();
    try {
      await action();
    } catch (error) {
      message = error.toString();
    } finally {
      busy = false;
      if (!_disposed) notifyListeners();
    }
  }

  @override
  void dispose() {
    _disposed = true;
    unawaited(_events?.cancel());
    super.dispose();
  }
}

Future<void> showDayMembership(
  BuildContext context,
  DayMembership membership,
) async {
  unawaited(membership.load());
  await showDialog<void>(
    context: context,
    builder: (context) => ListenableBuilder(
      listenable: membership,
      builder: (context, _) => AlertDialog(
        title: const Text('WithDay Pro'),
        content: SingleChildScrollView(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: [
              Text(membership.active ? '会员已生效' : '创建更多协作分组、添加更多成员、置顶倒数日。'),
              if (!membership.configured) const Text('尚未配置此开发构建的商店商品。'),
              if (membership.busy) const LinearProgressIndicator(),
              if (membership.configured &&
                  membership.products.isEmpty &&
                  !membership.busy)
                const Text('没有可售商品，请检查测试商店与商品 ID。'),
              for (final item in membership.products)
                TextButton(
                  onPressed: membership.busy
                      ? null
                      : () => membership.purchase(item),
                  child: Text('${item.title} · ${item.price}'),
                ),
              if (membership.configured) ...[
                TextButton(
                  onPressed: membership.busy
                      ? null
                      : () => membership.restore(),
                  child: const Text('恢复购买'),
                ),
                TextButton(
                  onPressed: () async {
                    final url = defaultTargetPlatform == TargetPlatform.iOS
                        ? 'https://apps.apple.com/account/subscriptions'
                        : 'https://play.google.com/store/account/subscriptions';
                    await launchUrl(
                      Uri.parse(url),
                      mode: LaunchMode.externalApplication,
                    );
                  },
                  child: const Text('管理订阅'),
                ),
              ],
              if (membership.message != null) Text(membership.message!),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('关闭'),
          ),
        ],
      ),
    ),
  );
}
