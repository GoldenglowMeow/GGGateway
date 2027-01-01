package com.gggateway.app

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.TextAutoSize
import androidx.compose.foundation.text.modifiers.TextAutoSizeLayoutScope
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ProvideTextStyle
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.lerp
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.error as accessibilityError
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

// Reduce the size slightly for a one-line fit. If wrapping is unavoidable,
// keep the preferred font size rather than shrinking an already wrapped label.
internal data class FitSingleLine(private val preferred: Int, private val minimum: Int) : TextAutoSize {
    override fun TextAutoSizeLayoutScope.getFontSize(constraints: Constraints, text: AnnotatedString): TextUnit {
        for (size in preferred downTo minimum) {
            val result = performLayout(constraints, text, size.sp)
            if (result.lineCount == 1 && !result.isLineEllipsized(0)) return size.sp
        }
        return preferred.sp
    }
}

/** The inset track is visual only. Each option retains the full row as its touch target. */
@Composable
internal fun <T> GatewaySegments(
    options: List<T>,
    selected: T,
    label: (T) -> String,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
    trackInset: Dp = 7.dp,
    onSelect: (T) -> Unit,
) {
    if (options.isEmpty()) return
    val colors = MaterialTheme.colorScheme
    val dark = isBridgeDarkTheme()
    val track = if (dark) Color(0xFF24252B) else Color(0xFFE4E5EA)
    val thumb = if (dark) Color(0xFF5C5D65) else Color.White
    val current = options.indexOf(selected)
    val fit = if (compact) FitSingleLine(preferred = 12, minimum = 10) else null
    val position by animateFloatAsState(current.coerceAtLeast(0).toFloat(), tween(180), label = "segment")
    Row(
        modifier.fillMaxWidth().height(IntrinsicSize.Min).selectableGroup().drawBehind {
            if (size.height < 16.dp.toPx()) return@drawBehind
            val inset = 2.5.dp.toPx()
            val top = trackInset.toPx()
            val width = size.width / options.size
            drawRoundRect(track, Offset(0f, top), Size(size.width, size.height - top * 2), CornerRadius(11.dp.toPx()))
            if (current >= 0) {
                val index = position.coerceIn(0f, options.lastIndex.toFloat())
                val left = (if (layoutDirection == LayoutDirection.Ltr) index else options.lastIndex - index) * width
                val origin = Offset(left + inset, top + inset)
                val rect = Size((width - inset * 2).coerceAtLeast(0f), size.height - (top + inset) * 2)
                val corners = CornerRadius(8.5.dp.toPx())
                drawRoundRect(Color.Black.copy(alpha = 0.08f), origin + Offset(0f, 1.dp.toPx()), rect, corners)
                drawRoundRect(thumb, origin, rect, corners)
            }
        },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        for (option in options) {
            val active = option == selected
            Box(
                Modifier.weight(1f).fillMaxHeight().heightIn(min = 48.dp)
                    .clip(RoundedCornerShape(11.dp))
                    .selectable(active, role = Role.RadioButton) { onSelect(option) }
                    .padding(horizontal = 4.dp, vertical = 9.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    label(option), color = if (active && dark) Color.White else colors.onSurface,
                    style = MaterialTheme.typography.labelLarge.copy(fontSize = 13.sp, lineHeight = 17.sp, fontFeatureSettings = "tnum"),
                    fontWeight = if (active) FontWeight.SemiBold else FontWeight.Medium,
                    textAlign = TextAlign.Center, maxLines = 2, overflow = TextOverflow.Ellipsis,
                    autoSize = fit,
                )
            }
        }
    }
}

@Composable
internal fun GatewaySwitch(checked: Boolean, onCheckedChange: (Boolean) -> Unit, label: String) {
    val colors = MaterialTheme.colorScheme
    val interaction = remember { MutableInteractionSource() }
    val pressed by interaction.collectIsPressedAsState()
    val progress = animateFloatAsState(if (checked) 1f else 0f, tween(180), label = "switch")
    val thumbWidth = animateFloatAsState(if (pressed) 33f else 29f, tween(100), label = "switch press")
    val off = if (isBridgeDarkTheme()) Color(0xFF393A40) else Color(0xFFD8DAE1)
    Box(
        Modifier.size(width = 54.dp, height = 28.dp).clip(CircleShape)
            .semantics { contentDescription = label }
            .toggleable(value = checked, role = Role.Switch, onValueChange = onCheckedChange,
                interactionSource = interaction, indication = LocalIndication.current)
            .drawBehind {
                val t = progress.value
                val inset = 2.5.dp.toPx()
                val radius = CornerRadius(size.height / 2)
                val width = thumbWidth.value.dp.toPx()
                val x = inset + (size.width - 2 * inset - width) * (if (layoutDirection == LayoutDirection.Rtl) 1f - t else t)
                val thumb = Size(width, size.height - 2 * inset)
                drawRoundRect(lerp(off, colors.primary, t), cornerRadius = radius)
                drawRoundRect(Color.Black.copy(alpha = 0.075f), Offset(x, inset + 0.7.dp.toPx()), thumb, radius)
                drawRoundRect(Color.White, Offset(x, inset), thumb, radius)
            },
    )
}

@Composable
internal fun GatewayAction(
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    tone: Color = MaterialTheme.colorScheme.primary,
    content: @Composable RowScope.() -> Unit,
) {
    FilledTonalButton(
        onClick = onClick, enabled = enabled,
        modifier = modifier.defaultMinSize(minWidth = 48.dp, minHeight = 34.dp),
        colors = ButtonDefaults.filledTonalButtonColors(
            containerColor = tone.copy(alpha = if (isBridgeDarkTheme()) 0.16f else 0.10f), contentColor = tone,
            disabledContainerColor = MaterialTheme.colorScheme.onSurface.copy(alpha = 0.055f),
            disabledContentColor = MaterialTheme.colorScheme.outline,
        ),
        contentPadding = PaddingValues(horizontal = 13.dp, vertical = 6.dp),
        content = content,
    )
}

@Composable
internal fun GatewaySearch(query: String, update: (String) -> Unit, prompt: String, modifier: Modifier = Modifier) {
    val colors = MaterialTheme.colorScheme
    val focus = LocalFocusManager.current
    val shape = RoundedCornerShape(13.dp)
    var focused by remember { mutableStateOf(false) }
    BasicTextField(
        value = query, onValueChange = update,
        modifier = modifier.fillMaxWidth().onFocusChanged { focused = it.isFocused }
            .semantics { contentDescription = prompt }
            .background(if (isBridgeDarkTheme()) colors.surfaceContainerLow else colors.surface, shape)
            .border(1.dp, if (focused) colors.primary.copy(alpha = 0.5f) else colors.outlineVariant, shape),
        textStyle = MaterialTheme.typography.bodyMedium.copy(color = colors.onSurface),
        cursorBrush = SolidColor(colors.primary), singleLine = true,
        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
        keyboardActions = KeyboardActions(onDone = { focus.clearFocus() }),
    ) { field ->
        Row(
            Modifier.heightIn(min = 46.dp).padding(start = 12.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Icon(BridgeIcons.Search, null, Modifier.size(20.dp), tint = colors.onSurfaceVariant)
            Box(Modifier.weight(1f).padding(horizontal = 8.dp, vertical = 8.dp)) {
                if (query.isEmpty()) Text(prompt, color = colors.onSurfaceVariant,
                    style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis,
                    autoSize = TextAutoSize.StepBased(minFontSize = 11.sp, maxFontSize = 14.sp))
                field()
            }
            if (query.isNotEmpty()) {
                IconButton(onClick = { update("") }, modifier = Modifier.size(46.dp)) {
                    Icon(BridgeIcons.Close, "清空搜索",
                        Modifier.size(18.dp).background(colors.outline, CircleShape).padding(3.dp), tint = colors.surface)
                }
            }
        }
    }
}

@Composable
internal fun GatewayEditor(
    value: String,
    onValueChange: (String) -> Unit,
    title: String,
    modifier: Modifier = Modifier,
    suffix: String? = null,
    enabled: Boolean = true,
    isError: Boolean = false,
    minLines: Int = 1,
    maxLines: Int = 1,
    textStyle: TextStyle = MaterialTheme.typography.bodyLarge,
    keyboardOptions: KeyboardOptions = KeyboardOptions.Default,
) {
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(16.dp)
    var focused by remember { mutableStateOf(false) }
    val border = when {
        isError -> colors.error
        focused -> colors.primary.copy(alpha = 0.55f)
        else -> colors.outlineVariant
    }
    BasicTextField(
        value = value, onValueChange = onValueChange, enabled = enabled,
        modifier = modifier.fillMaxWidth().onFocusChanged { focused = it.isFocused }
            .semantics {
                contentDescription = title
                if (isError) accessibilityError("输入无效")
            }
            .background(colors.surface, shape).border(1.dp, border, shape).padding(14.dp),
        minLines = minLines, maxLines = maxLines, singleLine = maxLines == 1,
        textStyle = textStyle.copy(color = colors.onSurface), cursorBrush = SolidColor(colors.primary),
        keyboardOptions = keyboardOptions,
    ) { field ->
        Row(verticalAlignment = Alignment.Top, horizontalArrangement = Arrangement.spacedBy(4.dp)) {
            Box(Modifier.weight(1f)) {
                if (value.isEmpty()) Text(title, style = textStyle, color = colors.outline)
                field()
            }
            if (suffix != null) Text(suffix, style = textStyle, color = colors.onSurfaceVariant)
        }
    }
}

/** Plain trailing value in a form row. Keep the keyboard and accessibility label on the editor. */
@Composable
internal fun GatewayNumber(
    title: String,
    value: String,
    onValueChange: (String) -> Unit,
    modifier: Modifier = Modifier,
    placeholder: String = "",
    enabled: Boolean = true,
    isError: Boolean = false,
    imeAction: ImeAction = ImeAction.Done,
    onDone: (() -> Unit)? = null,
) {
    val colors = MaterialTheme.colorScheme
    val focus = LocalFocusManager.current
    val style = MaterialTheme.typography.bodyLarge.copy(fontFeatureSettings = "tnum", textAlign = TextAlign.End)
    var focused by remember { mutableStateOf(false) }
    BasicTextField(
        value, onValueChange, singleLine = true, enabled = enabled,
        modifier = modifier.onFocusChanged { focused = it.isFocused }
            .semantics {
                contentDescription = title
                if (isError) accessibilityError("输入无效")
            },
        textStyle = style.copy(color = when {
            isError -> colors.error
            focused -> colors.primary
            else -> colors.onSurface
        }),
        cursorBrush = SolidColor(colors.primary),
        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number, imeAction = imeAction),
        keyboardActions = KeyboardActions(onDone = { onDone?.invoke(); focus.clearFocus() }),
    ) { field ->
        Box(Modifier.fillMaxWidth().heightIn(min = 48.dp).padding(vertical = 8.dp), contentAlignment = Alignment.CenterEnd) {
            if (value.isEmpty()) Text(placeholder, style = style, color = if (isError) colors.error else colors.outline)
            field()
        }
    }
}

@Composable
internal fun GatewayMenu(expanded: Boolean, onDismissRequest: () -> Unit, content: @Composable ColumnScope.() -> Unit) {
    DropdownMenu(
        expanded = expanded, onDismissRequest = onDismissRequest,
        modifier = Modifier.widthIn(min = 160.dp),
        shape = RoundedCornerShape(16.dp), containerColor = MaterialTheme.colorScheme.surface,
        tonalElevation = 0.dp, shadowElevation = 7.dp,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        content = content,
    )
}

@Composable
internal fun GatewayDialog(
    onDismissRequest: () -> Unit,
    title: @Composable () -> Unit,
    confirmButton: @Composable () -> Unit,
    dismissButton: (@Composable () -> Unit)? = null,
    text: (@Composable () -> Unit)? = null,
) {
    val colors = MaterialTheme.colorScheme
    AlertDialog(
        onDismissRequest = onDismissRequest, confirmButton = confirmButton, dismissButton = dismissButton,
        shape = RoundedCornerShape(24.dp), containerColor = colors.surface, tonalElevation = 0.dp,
        titleContentColor = colors.onSurface, textContentColor = colors.onSurfaceVariant,
        title = { ProvideTextStyle(MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.SemiBold), title) },
        text = text,
    )
}

@Composable
internal fun GatewayFilterPill(label: String, selected: Boolean, choose: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    Text(
        label,
        modifier = Modifier.clip(CircleShape)
            .background(if (selected) colors.onSurface else colors.surface)
            .selectable(selected, role = Role.RadioButton, onClick = choose)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        color = if (selected) colors.surface else colors.onSurface,
        style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"),
        fontWeight = FontWeight.SemiBold,
        maxLines = 1,
    )
}

@Composable
internal fun GatewayRowIcon(icon: ImageVector, enabled: Boolean = true) {
    val colors = MaterialTheme.colorScheme
    val tone = if (enabled) colors.primary else colors.outline
    Box(
        Modifier.size(30.dp).background(tone.badgeBackground(), RoundedCornerShape(8.dp)),
        contentAlignment = Alignment.Center,
    ) {
        Icon(icon, null, Modifier.size(19.dp), tint = tone)
    }
}

@Composable
internal fun GatewayNavigationRow(
    icon: ImageVector,
    title: String,
    enabled: Boolean = true,
    summary: @Composable () -> Unit = {},
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Row(
        Modifier.fillMaxWidth().clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .heightIn(min = 54.dp).padding(horizontal = 14.dp, vertical = 9.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        GatewayRowIcon(icon, enabled)
        FlowRow(
            Modifier.weight(1f), horizontalArrangement = Arrangement.SpaceBetween,
            itemVerticalAlignment = Alignment.CenterVertically,
        ) {
            Text(title, Modifier.padding(end = 6.dp), style = MaterialTheme.typography.bodyLarge,
                color = if (enabled) colors.onSurface else colors.outline)
            summary()
        }
        Icon(BridgeIcons.Chevron, null, Modifier.size(16.dp), tint = colors.outline.copy(alpha = 0.8f))
    }
}

@Composable
internal fun GatewayActionRow(
    title: String,
    icon: ImageVector,
    enabled: Boolean = true,
    tone: Color = MaterialTheme.colorScheme.primary,
    onClick: () -> Unit,
) {
    val color = if (enabled) tone else MaterialTheme.colorScheme.outline
    Row(
        Modifier.fillMaxWidth().clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .heightIn(min = 50.dp).padding(horizontal = 15.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        Icon(icon, null, Modifier.size(19.dp), tint = color)
        Text(title, color = color, style = MaterialTheme.typography.bodyLarge)
    }
}
