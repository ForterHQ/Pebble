package com.pebble.demo

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.layout.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.platform.LocalContext
import com.android.billingclient.api.*

internal class DayMembership(context: Context) {
    private val ids = BuildConfig.WITHDAY_SUBSCRIPTION_PRODUCTS.split(',').map(String::trim).filter(String::isNotEmpty).toSet()
    val configured = ids.isNotEmpty()
    var products by mutableStateOf<List<ProductDetails>>(emptyList()); private set
    var active by mutableStateOf(false); private set
    var busy by mutableStateOf(false); private set
    var message by mutableStateOf<String?>(null); private set
    private var closed = false
    private var connecting = false
    private val billing = BillingClient.newBuilder(context.applicationContext)
        .enablePendingPurchases(PendingPurchasesParams.newBuilder().enableOneTimeProducts().build())
        .enableAutoServiceReconnection()
        .setListener { result, purchases ->
            busy = false
            if (closed) return@setListener
            if (result.responseCode == BillingClient.BillingResponseCode.OK) {
                if (purchases.orEmpty().any { it.purchaseState == Purchase.PurchaseState.PENDING }) message = "购买正在等待批准。"
                refresh()
            } else if (result.responseCode != BillingClient.BillingResponseCode.USER_CANCELED) {
                message = result.debugMessage.ifBlank { "购买没有完成。" }
            }
        }.build()

    fun load() = connect {
        if (ids.isEmpty()) return@connect
        val request = QueryProductDetailsParams.newBuilder().setProductList(ids.map { id ->
            QueryProductDetailsParams.Product.newBuilder().setProductId(id).setProductType(BillingClient.ProductType.SUBS).build()
        }).build()
        billing.queryProductDetailsAsync(request) { result, data ->
            if (closed) return@queryProductDetailsAsync
            if (result.responseCode == BillingClient.BillingResponseCode.OK) products = data.productDetailsList
            else message = result.debugMessage.ifBlank { "无法读取订阅方案。" }
        }
        query(false)
    }

    fun refresh() = connect { query(false) }
    fun restore() = connect { query(true) }

    private fun query(restoring: Boolean) {
        billing.queryPurchasesAsync(QueryPurchasesParams.newBuilder().setProductType(BillingClient.ProductType.SUBS).build()) { result, list ->
            if (closed) return@queryPurchasesAsync
            if (result.responseCode != BillingClient.BillingResponseCode.OK) {
                message = result.debugMessage.ifBlank { "无法读取购买状态。" }
                if (restoring) busy = false
                return@queryPurchasesAsync
            }
            val purchased = list.filter { it.purchaseState == Purchase.PurchaseState.PURCHASED && it.products.any(ids::contains) }
            active = purchased.any(Purchase::isAcknowledged)
            if (restoring) {
                busy = false
                message = if (purchased.isEmpty()) "没有可恢复的有效订阅。" else "已读取 Play 的购买状态。"
            }
            purchased.filterNot(Purchase::isAcknowledged).forEach { item ->
                billing.acknowledgePurchase(AcknowledgePurchaseParams.newBuilder().setPurchaseToken(item.purchaseToken).build()) { ack ->
                    if (closed) return@acknowledgePurchase
                    if (ack.responseCode == BillingClient.BillingResponseCode.OK) {
                        active = true
                        message = "购买已完成。"
                    } else message = ack.debugMessage.ifBlank { "无法确认购买，请重试恢复。" }
                }
            }
        }
    }

    private fun connect(action: () -> Unit) {
        if (!configured || closed) return
        if (billing.isReady) { action(); return }
        if (connecting) return
        connecting = true
        busy = true
        billing.startConnection(object : BillingClientStateListener {
            override fun onBillingSetupFinished(result: BillingResult) {
                connecting = false
                busy = false
                if (closed) return
                if (result.responseCode == BillingClient.BillingResponseCode.OK) action()
                else message = result.debugMessage.ifBlank { "此设备无法连接 Google Play。" }
            }
            override fun onBillingServiceDisconnected() { connecting = false; busy = false }
        })
    }

    fun purchase(activity: Activity, product: ProductDetails, offer: ProductDetails.SubscriptionOfferDetails) {
        connect {
            val params = BillingFlowParams.ProductDetailsParams.newBuilder().setProductDetails(product).setOfferToken(offer.offerToken).build()
            val result = billing.launchBillingFlow(activity, BillingFlowParams.newBuilder().setProductDetailsParamsList(listOf(params)).build())
            if (result.responseCode != BillingClient.BillingResponseCode.OK) message = result.debugMessage.ifBlank { "无法打开 Google Play 购买。" }
        }
    }

    fun close() { closed = true; billing.endConnection() }
}

internal val LocalDayMembership = staticCompositionLocalOf<DayMembership?> { null }
internal val LocalMembershipPrompt = staticCompositionLocalOf<() -> Unit> { {} }

@Composable
internal fun MembershipDialog(membership: DayMembership, onClose: () -> Unit) {
    val context = LocalContext.current
    val activity = generateSequence(context) { (it as? ContextWrapper)?.baseContext }.filterIsInstance<Activity>().firstOrNull()
    LaunchedEffect(membership) { membership.load() }
    AlertDialog(onDismissRequest = onClose, title = { Text("WithDay Pro") }, text = {
        Column {
            Text(if (membership.active) "会员已生效" else "创建更多协作分组、添加更多成员、置顶倒数日。")
            if (!membership.configured) Text("此开发构建尚未配置 Google Play 商品。")
            else if (membership.products.isEmpty() && !membership.busy) Text("没有可售商品，请检查测试商店与商品 ID。")
            if (membership.busy) LinearProgressIndicator()
            membership.products.forEach { product ->
                product.subscriptionOfferDetails.orEmpty().filter { it.offerId == null }.forEach { offer ->
                    val price = offer.pricingPhases.pricingPhaseList.lastOrNull()?.formattedPrice.orEmpty()
                    TextButton(onClick = { activity?.let { membership.purchase(it, product, offer) } }, enabled = activity != null) {
                        Text("${product.name} · $price")
                    }
                }
            }
            if (membership.configured) {
                TextButton(membership::restore, enabled = !membership.busy) { Text("恢复购买") }
                TextButton({
                    val link = Uri.parse("https://play.google.com/store/account/subscriptions")
                    runCatching { context.startActivity(Intent(Intent.ACTION_VIEW, link)) }
                }) { Text("管理订阅") }
            }
            membership.message?.let { Text(it) }
        }
    }, confirmButton = { TextButton(onClose) { Text("关闭") } })
}
