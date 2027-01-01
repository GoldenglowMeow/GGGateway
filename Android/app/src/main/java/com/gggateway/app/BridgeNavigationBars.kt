package com.gggateway.app

import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.CenterAlignedTopAppBar
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBarDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

private val LocalTabBarHeight = compositionLocalOf { 0.dp }

// Scaffold measures the real bar including the system gesture inset. Only the end of
// each list needs that space, so content can scroll behind the floating capsule.
@Composable
internal fun GatewayPageBody(padding: PaddingValues, showTabs: Boolean, content: @Composable () -> Unit) {
    val bodyPadding = remember(padding, showTabs) {
        if (showTabs) object : PaddingValues by padding {
            override fun calculateBottomPadding() = 0.dp
        } else padding
    }
    val keyboardHeight = WindowInsets.ime.getBottom(LocalDensity.current)
    val barHeight = if (showTabs && keyboardHeight == 0) padding.calculateBottomPadding() else 0.dp
    Box(Modifier.fillMaxSize().padding(bodyPadding).consumeWindowInsets(bodyPadding)) {
        CompositionLocalProvider(LocalTabBarHeight provides barHeight, content = content)
    }
}

@Composable
internal fun tabListPadding(horizontal: Dp = 16.dp, top: Dp = 8.dp, bottom: Dp = 12.dp) =
    PaddingValues(start = horizontal, top = top, end = horizontal, bottom = bottom + LocalTabBarHeight.current)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun GatewayTopBar(
    detail: Boolean,
    title: @Composable () -> Unit,
    navigationIcon: @Composable () -> Unit,
    actions: @Composable RowScope.() -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val style = TopAppBarDefaults.topAppBarColors(
        containerColor = colors.background,
        titleContentColor = colors.onBackground,
        navigationIconContentColor = colors.onBackground,
        actionIconContentColor = colors.primary,
    )
    val buttons: @Composable RowScope.() -> Unit = {
        Row(Modifier.padding(end = 8.dp), verticalAlignment = Alignment.CenterVertically, content = actions)
    }
    if (detail) {
        CenterAlignedTopAppBar(
            title = title, colors = style, actions = buttons, expandedHeight = 56.dp,
            navigationIcon = { Box(Modifier.padding(start = 8.dp)) { navigationIcon() } },
        )
    } else {
        TopAppBar(title = title, colors = style, actions = buttons, expandedHeight = 56.dp)
    }
}

@Composable
internal fun GatewayBackButton(enabled: Boolean, onClick: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    IconButton(onClick = onClick, enabled = enabled) {
        Box(
            Modifier.size(40.dp).background(if (isBridgeDarkTheme()) colors.surfaceVariant else colors.surface, CircleShape),
            contentAlignment = Alignment.Center,
        ) {
            Icon(BridgeIcons.Chevron, "返回", Modifier.size(23.dp).rotate(180f))
        }
    }
}

@Composable
internal fun GatewayTabBar(current: MainTab, attention: Int, select: (MainTab) -> Unit) {
    val colors = MaterialTheme.colorScheme
    val tabs = MainTab.entries
    val position by animateFloatAsState(current.ordinal.toFloat(), tween(200), label = "navigation")
    val activeFill = if (isBridgeDarkTheme()) colors.surfaceVariant else colors.surfaceContainerLow
    Box(
        Modifier.fillMaxWidth().windowInsetsPadding(NavigationBarDefaults.windowInsets)
            .padding(horizontal = 14.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Surface(
            modifier = Modifier.widthIn(max = 520.dp).fillMaxWidth(),
            shape = CircleShape, color = colors.surface,
            border = BorderStroke(1.dp, strongBorderColor()), shadowElevation = 4.dp,
        ) {
            Row(
                Modifier.padding(5.dp).selectableGroup().drawBehind {
                    val width = size.width / tabs.size
                    val index = if (layoutDirection == LayoutDirection.Ltr) position else tabs.lastIndex - position
                    drawRoundRect(activeFill, Offset(index * width, 0f), Size(width, size.height), CornerRadius(size.height / 2))
                },
                verticalAlignment = Alignment.CenterVertically,
            ) {
                for (tab in tabs) {
                    val selected = current == tab
                    val tint = if (selected) colors.primary else colors.onSurface
                    Column(
                        Modifier.weight(1f).clip(CircleShape)
                            .selectable(selected, role = Role.Tab) { select(tab) }
                            .heightIn(min = 50.dp).padding(vertical = 4.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(1.dp, Alignment.CenterVertically),
                    ) {
                        BadgedBox(badge = {
                            if (tab == MainTab.ACCOUNTS && attention > 0) {
                                androidx.compose.material3.Badge {
                                    Text(number(attention), Modifier.semantics { contentDescription = "$attention 个账号需要处理" })
                                }
                            }
                        }) {
                            Icon(tab.icon, null, Modifier.size(23.dp), tint = tint)
                        }
                        Text(tab.title, color = tint, style = MaterialTheme.typography.labelSmall,
                            fontSize = 10.5.sp, lineHeight = 14.sp, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        }
    }
}
