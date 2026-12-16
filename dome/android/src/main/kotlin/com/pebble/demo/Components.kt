package com.pebble.demo

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.FiberManualRecord
import androidx.compose.material3.*
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp

@Composable internal fun Secondary(text: String, modifier: Modifier = Modifier) =
    Text(text, modifier, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)

@Composable internal fun ErrorText(text: String?) {
    if (text != null) Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
}

@Composable internal fun Loading(text: String, modifier: Modifier = Modifier) {
    Row(modifier, horizontalArrangement = Arrangement.spacedBy(10.dp, Alignment.CenterHorizontally),
        verticalAlignment = Alignment.CenterVertically) {
        CircularProgressIndicator(Modifier.size(18.dp), strokeWidth = 2.dp)
        Secondary(text)
    }
}

@Composable
internal fun PageToolbar(
    title: String, leading: @Composable () -> Unit = {}, trailing: @Composable () -> Unit = {},
) {
    Box(Modifier.fillMaxWidth().height(52.dp), contentAlignment = Alignment.Center) {
        Box(Modifier.align(Alignment.CenterStart)) { leading() }
        Text(title, style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
        Box(Modifier.align(Alignment.CenterEnd)) { trailing() }
    }
}

@Composable
internal fun SectionLabel(text: String) = Secondary(text, Modifier.padding(start = 12.dp, top = 8.dp))

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun EditorSheet(
    title: String, busy: Boolean, valid: Boolean, dismiss: () -> Unit, save: () -> Unit,
    content: @Composable ColumnScope.() -> Unit,
) {
    ModalBottomSheet(onDismissRequest = { if (!busy) dismiss() },
        sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = false,
            confirmValueChange = { it != SheetValue.Hidden || !busy }),
        containerColor = MaterialTheme.colorScheme.background, contentWindowInsets = { WindowInsets.safeDrawing }) {
        PageToolbar(title,
            leading = { TextButton(dismiss, enabled = !busy) { Text("取消") } },
            trailing = { TextButton(save, enabled = valid && !busy) { Text("保存", fontWeight = FontWeight.SemiBold) } })
        Column(Modifier.fillMaxWidth().heightIn(min = 260.dp, max = 520.dp).imePadding()
            .verticalScroll(rememberScrollState()).padding(horizontal = 18.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp), content = content)
    }
}

@Composable
internal fun Panel(content: @Composable ColumnScope.() -> Unit) {
    Column(Modifier.fillMaxWidth().background(MaterialTheme.colorScheme.surface, RoundedCornerShape(14.dp))
        .padding(horizontal = 14.dp, vertical = 8.dp), content = content)
}

@Composable
internal fun TagPill(tag: Tag, modifier: Modifier = Modifier) {
    val color = tagColor(tag.color)
    Row(modifier.background(color.copy(alpha = 0.16f), CircleShape).padding(horizontal = 9.dp, vertical = 4.dp),
        horizontalArrangement = Arrangement.spacedBy(5.dp), verticalAlignment = Alignment.CenterVertically) {
        Icon(Icons.Default.FiberManualRecord, null, Modifier.size(6.dp), tint = color)
        Text(tag.name, style = MaterialTheme.typography.labelSmall, maxLines = 1)
    }
}

internal val tagColors = listOf("blue", "green", "orange", "pink", "purple", "red")
internal val tagColorNames = listOf("蓝色", "绿色", "橙色", "粉色", "紫色", "红色")
internal fun tagColor(name: String): Color = when (name) {
    "green" -> Color(0xff34c759)
    "orange" -> Color(0xffff9500)
    "pink" -> Color(0xffff2d55)
    "purple" -> Color(0xffaf52de)
    "red" -> Color(0xffff3b30)
    else -> Color(0xff007aff)
}

@Composable
internal fun ConfirmDelete(title: String, message: String, action: String, dismiss: () -> Unit, confirm: () -> Unit) {
    AlertDialog(dismiss, title = { Text(title) }, text = { Text(message) },
        dismissButton = { TextButton(dismiss) { Text("取消") } },
        confirmButton = { TextButton(confirm) { Text(action, color = MaterialTheme.colorScheme.error) } })
}
