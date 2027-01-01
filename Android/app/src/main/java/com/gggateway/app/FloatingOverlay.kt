package com.gggateway.app

import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.content.res.Configuration
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.PixelFormat
import android.graphics.RadialGradient
import android.graphics.Shader
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.view.Gravity
import android.view.MotionEvent
import android.view.View
import android.view.ViewConfiguration
import android.view.WindowManager
import android.view.animation.DecelerateInterpolator
import android.view.animation.LinearInterpolator
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.asAndroidPath
import androidx.core.content.edit
import com.gggateway.gateway.OverlayStyle
import kotlin.math.PI
import kotlin.math.hypot
import kotlin.math.roundToInt
import kotlin.math.sin

internal enum class OverlayOrbState {
    STARTING,
    RUNNING,
    GENERATING,
    ERROR,
}

/** Shared drag and persistence bounds for the top of the overlay window. */
internal class OverlayVerticalRange(screenHeight: Int, windowHeight: Int, margin: Int) {
    private val available = (screenHeight - windowHeight).coerceAtLeast(0)
    private val top = minOf(margin, available / 2)
    private val bottom = available - top

    fun clamp(y: Int) = y.coerceIn(top, bottom)
    fun fraction(y: Int) = (clamp(y) - top).toFloat() / (bottom - top).coerceAtLeast(1)
    fun position(fraction: Float) = top + ((bottom - top) * fraction.coerceIn(0f, 1f)).roundToInt()
}

internal class FloatingOverlayController(
    private val context: Context,
    private val onError: (String) -> Unit = {},
) {
    private enum class EdgeSide { LEFT, RIGHT }

    private val windowManager = context.getSystemService(WindowManager::class.java)
    private val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val density = context.resources.displayMetrics.density
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop.toFloat()

    private val orbDiameterPx = dp(34f)
    private val orbRadiusPx = orbDiameterPx / 2f
    private val shadowPadPx = dp(6f)
    private val awakeSizePx = (orbDiameterPx + shadowPadPx * 2f).roundToInt()
    private val dockedWidthPx = (orbRadiusPx + shadowPadPx).roundToInt()
    private val edgeMarginPx = dp(8f).roundToInt()
    private val verticalSafeMarginPx = dp(52f).roundToInt()
    private val stealthDotSizePx = dp(8f).roundToInt()
    private val stealthDotMarginPx = dp(6f).roundToInt()

    private var orbView: OverlayOrbView? = null
    private var stealthView: StealthDotView? = null
    private var layoutParams: WindowManager.LayoutParams? = null
    private var attached = false
    private var attachedStyle: OverlayStyle? = null

    private var side: EdgeSide = if (prefs.getString(KEY_SIDE, "RIGHT") == "LEFT") EdgeSide.LEFT else EdgeSide.RIGHT
    private var yFraction: Float = prefs.getFloat(KEY_Y_FRACTION, 0.38f).takeIf { it.isFinite() } ?: 0.38f
    private var dockProgress: Float = 0f
    private var isDocked: Boolean = false
    private var dragging: Boolean = false

    private var currentState: OverlayOrbState = OverlayOrbState.RUNNING
    private var currentDark: Boolean = false

    private var dockAnimator: ValueAnimator? = null
    private var snapAnimator: ValueAnimator? = null
    private val idleDockRunnable = Runnable { if (attached && attachedStyle == OverlayStyle.ORB && !dragging) animateDock(true) }

    fun show(state: OverlayOrbState, dark: Boolean, style: OverlayStyle) {
        currentState = state
        currentDark = dark
        if (!Settings.canDrawOverlays(context)) {
            hide()
            return
        }
        val wm = windowManager ?: return
        if (attached && attachedStyle != style) {
            hide()
        }
        if (!attached) {
            when (style) {
                OverlayStyle.ORB -> attachOrb(wm, state, dark)
                OverlayStyle.STEALTH_DOT -> attachStealthDot(wm)
            }
        } else {
            orbView?.applyVisualState(state, dark)
        }
    }

    private fun attachOrb(wm: WindowManager, state: OverlayOrbState, dark: Boolean) {
        val (screenW, screenH) = screenBounds()
        val params = WindowManager.LayoutParams(
            awakeSizePx,
            awakeSizePx,
            WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY,
            WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or WindowManager.LayoutParams.FLAG_NOT_TOUCH_MODAL,
            PixelFormat.TRANSLUCENT,
        ).apply {
            gravity = Gravity.TOP or Gravity.START
            x = awakeEdgeX(screenW)
            y = resolvedY(screenH)
        }
        val view = OverlayOrbView(context).apply {
            contentDescription = "GG Gateway 悬浮球"
            applyVisualState(state, dark)
            setDockProgress(0f, side == EdgeSide.LEFT)
        }
        attachTouchHandler(view)
        val result = runCatching { wm.addView(view, params) }
        if (result.isFailure) {
            view.stopAnimations()
            val error = result.exceptionOrNull()
            onError("悬浮球挂载失败：${error?.message ?: error?.javaClass?.simpleName ?: "未知错误"}")
            return
        }
        orbView = view
        layoutParams = params
        attached = true
        attachedStyle = OverlayStyle.ORB
        dockProgress = 0f
        isDocked = false
        scheduleIdleDock()
    }

    private fun attachStealthDot(wm: WindowManager) {
        val params = WindowManager.LayoutParams(
            stealthDotSizePx,
            stealthDotSizePx,
            WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY,
            WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE,
            PixelFormat.TRANSLUCENT,
        ).apply {
            gravity = Gravity.TOP or Gravity.END
            x = stealthDotMarginPx
            y = stealthDotMarginPx
            // Window alpha stays well above OEM invisible-window heuristics and below Android 12+ 0.80 touch ceiling.
            alpha = 0.5f
        }
        val view = StealthDotView(context).apply {
            importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
        }
        val result = runCatching { wm.addView(view, params) }
        if (result.isFailure) {
            val error = result.exceptionOrNull()
            onError("隐藏窗口挂载失败：${error?.message ?: error?.javaClass?.simpleName ?: "未知错误"}")
            return
        }
        stealthView = view
        layoutParams = params
        attached = true
        attachedStyle = OverlayStyle.STEALTH_DOT
    }

    fun hide() {
        mainHandler.removeCallbacks(idleDockRunnable)
        dockAnimator?.cancel()
        dockAnimator = null
        snapAnimator?.cancel()
        snapAnimator = null
        dragging = false
        val orb = orbView
        val stealth = stealthView
        orbView = null
        stealthView = null
        layoutParams = null
        attachedStyle = null
        if (attached) {
            attached = false
            orb?.stopAnimations()
            orb?.let { runCatching { windowManager?.removeViewImmediate(it) } }
            stealth?.let { runCatching { windowManager?.removeViewImmediate(it) } }
        }
    }

    fun onConfigurationChanged(config: Configuration) {
        if (!attached || attachedStyle != OverlayStyle.ORB) return
        val params = layoutParams ?: return
        mainHandler.removeCallbacks(idleDockRunnable)
        snapAnimator?.cancel()
        snapAnimator = null
        dockAnimator?.cancel()
        dockAnimator = null
        dragging = false
        dockProgress = if (isDocked) 1f else 0f
        val (screenW, screenH) = screenBounds()
        params.y = resolvedY(screenH)
        applyHorizontalGeometry(params, screenW, dockProgress)
        updateWindowLayout()
        if (!isDocked) scheduleIdleDock()
    }

    private fun attachTouchHandler(view: OverlayOrbView) {
        var downRawX = 0f
        var downRawY = 0f
        var startCenterX = 0f
        var startCenterY = 0f

        view.setOnTouchListener(object : View.OnTouchListener {
            @SuppressLint("ClickableViewAccessibility")
            override fun onTouch(v: View, event: MotionEvent): Boolean {
                val params = layoutParams ?: return false
                val (screenW, screenH) = screenBounds()
                when (event.actionMasked) {
                    MotionEvent.ACTION_DOWN -> {
                        mainHandler.removeCallbacks(idleDockRunnable)
                        snapAnimator?.cancel()
                        dockAnimator?.cancel()
                        downRawX = event.rawX
                        downRawY = event.rawY
                        startCenterX = currentOrbScreenCenterX(params, screenW)
                        startCenterY = params.y + awakeSizePx / 2f
                        dragging = false
                        if (isDocked || dockProgress > 0f) {
                            animateDock(false)
                        }
                        return true
                    }

                    MotionEvent.ACTION_MOVE -> {
                        val dx = event.rawX - downRawX
                        val dy = event.rawY - downRawY
                        if (!dragging && hypot(dx, dy) > touchSlop) {
                            dragging = true
                            dockAnimator?.cancel()
                            dockProgress = 0f
                            isDocked = false
                            params.width = awakeSizePx
                            view.setDockProgress(0f, side == EdgeSide.LEFT)
                        }
                        if (dragging) {
                            val minCenterX = orbRadiusPx
                            val maxCenterX = (screenW - orbRadiusPx).coerceAtLeast(minCenterX)
                            val centerX = (startCenterX + dx).coerceIn(minCenterX, maxCenterX)
                            params.x = (centerX - awakeSizePx / 2f).roundToInt().coerceIn(0, (screenW - awakeSizePx).coerceAtLeast(0))
                            params.y = verticalRange(screenH).clamp((startCenterY + dy - awakeSizePx / 2f).roundToInt())
                            updateWindowLayout()
                        }
                        return true
                    }

                    MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
                        val wasDragging = dragging
                        dragging = false
                        if (!wasDragging && event.actionMasked == MotionEvent.ACTION_UP) {
                            v.performClick()
                            openGatewayApp()
                            scheduleIdleDock()
                        } else {
                            val centerX = params.x + params.width / 2f
                            side = if (centerX < screenW / 2f) EdgeSide.LEFT else EdgeSide.RIGHT
                            yFraction = verticalRange(screenH).fraction(params.y)
                            prefs.edit {
                                putString(KEY_SIDE, side.name)
                                putFloat(KEY_Y_FRACTION, yFraction)
                            }
                            animateSnapToAwakeEdge(screenW)
                        }
                        return true
                    }
                }
                return false
            }
        })
    }

    private fun openGatewayApp() {
        val intent = Intent(context, MainActivity::class.java).apply {
            addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP or Intent.FLAG_ACTIVITY_CLEAR_TOP)
        }
        runCatching { context.startActivity(intent) }
    }

    private fun scheduleIdleDock() {
        mainHandler.removeCallbacks(idleDockRunnable)
        mainHandler.postDelayed(idleDockRunnable, IDLE_DOCK_DELAY_MS)
    }

    private fun animateSnapToAwakeEdge(screenW: Int) {
        val params = layoutParams ?: return
        snapAnimator?.cancel()
        val fromX = params.x
        val toX = awakeEdgeX(screenW)
        if (fromX == toX) {
            scheduleIdleDock()
            return
        }
        snapAnimator = ValueAnimator.ofInt(fromX, toX).apply {
            duration = 220L
            interpolator = DecelerateInterpolator()
            addUpdateListener { anim ->
                val current = layoutParams ?: return@addUpdateListener
                current.x = anim.animatedValue as Int
                updateWindowLayout()
            }
            addListener(object : android.animation.AnimatorListenerAdapter() {
                override fun onAnimationEnd(animation: android.animation.Animator) {
                    if (attached && !dragging) scheduleIdleDock()
                }
            })
            start()
        }
    }

    private fun animateDock(dock: Boolean) {
        if (!attached) return
        val target = if (dock) 1f else 0f
        isDocked = dock
        dockAnimator?.cancel()
        val from = dockProgress
        if (from == target) {
            val params = layoutParams ?: return
            val (screenW, _) = screenBounds()
            applyHorizontalGeometry(params, screenW, target)
            updateWindowLayout()
            return
        }
        dockAnimator = ValueAnimator.ofFloat(from, target).apply {
            duration = if (dock) 280L else 180L
            interpolator = DecelerateInterpolator()
            addUpdateListener { anim ->
                val p = anim.animatedValue as Float
                dockProgress = p
                val params = layoutParams ?: return@addUpdateListener
                val (screenW, _) = screenBounds()
                applyHorizontalGeometry(params, screenW, p)
                updateWindowLayout()
            }
            start()
        }
    }

    private fun applyHorizontalGeometry(params: WindowManager.LayoutParams, screenW: Int, progress: Float) {
        val width = lerpInt(awakeSizePx, dockedWidthPx, progress)
        params.width = width
        params.x = if (side == EdgeSide.LEFT) {
            lerpInt(edgeMarginPx, 0, progress)
        } else {
            val awakeX = (screenW - awakeSizePx - edgeMarginPx).coerceAtLeast(0)
            val dockedX = (screenW - width).coerceAtLeast(0)
            lerpInt(awakeX, dockedX, progress)
        }
        orbView?.setDockProgress(progress, side == EdgeSide.LEFT)
    }

    private fun currentOrbScreenCenterX(params: WindowManager.LayoutParams, screenW: Int): Float {
        return if (side == EdgeSide.LEFT) {
            params.x + lerpFloat(awakeSizePx / 2f, 0f, dockProgress)
        } else {
            params.x + lerpFloat(awakeSizePx / 2f, params.width.toFloat(), dockProgress)
        }.coerceIn(0f, screenW.toFloat())
    }

    private fun awakeEdgeX(screenW: Int): Int =
        if (side == EdgeSide.LEFT) edgeMarginPx else (screenW - awakeSizePx - edgeMarginPx).coerceAtLeast(0)

    private fun verticalRange(screenH: Int) = OverlayVerticalRange(screenH, awakeSizePx, verticalSafeMarginPx)
    private fun resolvedY(screenH: Int): Int = verticalRange(screenH).position(yFraction)

    private fun updateWindowLayout() {
        val view = orbView ?: return
        val params = layoutParams ?: return
        if (attached && view.isAttachedToWindow) {
            runCatching { windowManager?.updateViewLayout(view, params) }
        }
    }

    private fun screenBounds(): Pair<Int, Int> {
        if (Build.VERSION.SDK_INT >= 30) {
            val bounds = windowManager?.currentWindowMetrics?.bounds
            if (bounds != null && bounds.width() > 0 && bounds.height() > 0) {
                return bounds.width() to bounds.height()
            }
        }
        val metrics = context.resources.displayMetrics
        return metrics.widthPixels to metrics.heightPixels
    }

    private fun dp(value: Float): Float = value * density

    private fun lerpFloat(a: Float, b: Float, t: Float): Float = a + (b - a) * t

    private fun lerpInt(a: Int, b: Int, t: Float): Int = (a + (b - a) * t).roundToInt()

    private class OverlayOrbView(context: Context) : View(context) {
        private val density = context.resources.displayMetrics.density
        private val orbDiameter = 34f * density
        private val orbRadius = orbDiameter / 2f
        private val shadowPad = 6f * density
        private val awakeCenter = orbRadius + shadowPad

        private var orbState: OverlayOrbState = OverlayOrbState.RUNNING
        private var darkTheme: Boolean = false
        private var dockProgress: Float = 0f
        private var dockLeft: Boolean = false
        private var breathPhase: Float = 0f

        private var pulseAnimator: ValueAnimator? = null

        private val fillPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.FILL }
        private val ringPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.STROKE }
        private val shadowPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { style = Paint.Style.FILL }
        private val starPath = Path()
        private var lastShadowCx = Float.NaN
        private var lastShadowCy = Float.NaN
        private var lastShadowDark: Boolean? = null

        override fun performClick(): Boolean {
            super.performClick()
            return true
        }

        fun applyVisualState(state: OverlayOrbState, dark: Boolean) {
            val changed = orbState != state || darkTheme != dark
            orbState = state
            darkTheme = dark
            syncPulseAnimator()
            if (changed) invalidate()
        }

        fun setDockProgress(progress: Float, left: Boolean) {
            dockProgress = progress.coerceIn(0f, 1f)
            dockLeft = left
            alpha = 1f - dockProgress * 0.44f
            invalidate()
        }

        fun stopAnimations() {
            pulseAnimator?.cancel()
            pulseAnimator = null
        }

        override fun onAttachedToWindow() {
            super.onAttachedToWindow()
            syncPulseAnimator()
        }

        override fun onDetachedFromWindow() {
            stopAnimations()
            super.onDetachedFromWindow()
        }

        private fun syncPulseAnimator() {
            val needsPulse = isAttachedToWindow && (orbState == OverlayOrbState.GENERATING || orbState == OverlayOrbState.STARTING)
            if (!needsPulse) {
                pulseAnimator?.cancel()
                pulseAnimator = null
                breathPhase = 0f
                return
            }
            if (pulseAnimator?.isRunning == true) return
            pulseAnimator?.cancel()
            pulseAnimator = ValueAnimator.ofFloat(0f, (2.0 * PI).toFloat()).apply {
                duration = 2400L
                repeatCount = ValueAnimator.INFINITE
                interpolator = LinearInterpolator()
                addUpdateListener { anim ->
                    breathPhase = ((sin((anim.animatedValue as Float).toDouble()) + 1.0) / 2.0).toFloat()
                    invalidate()
                }
                start()
            }
        }

        override fun onDraw(canvas: Canvas) {
            val w = width.toFloat()
            val h = height.toFloat()
            if (w <= 0f || h <= 0f) return

            val cx = if (dockLeft) {
                awakeCenter * (1f - dockProgress)
            } else {
                awakeCenter + (w - awakeCenter) * dockProgress
            }
            val cy = h / 2f

            val isGen = orbState == OverlayOrbState.GENERATING
            val isStart = orbState == OverlayOrbState.STARTING
            val isErr = orbState == OverlayOrbState.ERROR

            // 1. Subtle soft radial shadow behind the disc (cached per position/theme for zero-alloc frames)
            val shadowCy = cy + 1.8f * density
            val shadowR = orbRadius + shadowPad * 0.92f
            if (lastShadowCx != cx || lastShadowCy != shadowCy || lastShadowDark != darkTheme) {
                shadowPaint.shader = RadialGradient(
                    cx,
                    shadowCy,
                    shadowR,
                    intArrayOf(
                        Color.argb(if (darkTheme) 115 else 38, 0, 0, 0),
                        Color.argb(if (darkTheme) 45 else 14, 0, 0, 0),
                        Color.TRANSPARENT,
                    ),
                    floatArrayOf(0.62f, 0.84f, 1f),
                    Shader.TileMode.CLAMP,
                )
                lastShadowCx = cx
                lastShadowCy = shadowCy
                lastShadowDark = darkTheme
            }
            canvas.drawCircle(cx, shadowCy, shadowR, shadowPaint)

            // 2. Clean white / deep dark circular disc
            fillPaint.color = if (darkTheme) 0xFF181A20.toInt() else 0xFFFFFFFF.toInt()
            canvas.drawCircle(cx, cy, orbRadius, fillPaint)

            // 3. Symmetrical 360° thin state ring (always visible on both left & right docked halves)
            val baseStroke = 1.6f * density
            ringPaint.strokeWidth = when (orbState) {
                OverlayOrbState.GENERATING -> baseStroke * 1.25f
                OverlayOrbState.ERROR -> baseStroke * 1.15f
                else -> baseStroke
            }
            ringPaint.color = when (orbState) {
                OverlayOrbState.RUNNING -> colorWithAlpha(if (darkTheme) 0xFFFF87B3.toInt() else 0xFFDD2E6C.toInt(), if (darkTheme) 0.46f else 0.38f)
                OverlayOrbState.GENERATING -> colorWithAlpha(
                    if (darkTheme) 0xFFFF87B3.toInt() else 0xFFDD2E6C.toInt(),
                    (if (darkTheme) 0.50f else 0.46f) + breathPhase * 0.46f,
                )
                OverlayOrbState.STARTING -> colorWithAlpha(
                    if (darkTheme) 0xFFFF9F38.toInt() else 0xFFEA7300.toInt(),
                    0.35f + breathPhase * 0.45f,
                )
                OverlayOrbState.ERROR -> colorWithAlpha(if (darkTheme) 0xFFF06A72.toInt() else 0xFFD73847.toInt(), if (darkTheme) 0.88f else 0.82f)
            }
            canvas.drawCircle(cx, cy, orbRadius - ringPaint.strokeWidth / 2f, ringPaint)

            // 4. Concentric pink G brand mark (exact GatewayArtwork.kt geometry)
            val outerColor: Int
            val middleColor: Int
            val innerColor: Int
            if (isErr) {
                outerColor = if (darkTheme) 0xFF7C828E.toInt() else 0xFF8E94A0.toInt()
                middleColor = if (darkTheme) 0xFF5C616B.toInt() else 0xFFB6BBC4.toInt()
                innerColor = if (darkTheme) 0xFF434750.toInt() else 0xFFD8DCE3.toInt()
            } else {
                outerColor = if (darkTheme) 0xFFEB96B5.toInt() else 0xFFE53978.toInt()
                middleColor = if (darkTheme) 0xFFBE5B81.toInt() else 0xFFF47FA9.toInt()
                innerColor = if (darkTheme) 0xFF782E4B.toInt() else 0xFFFBC5D9.toInt()
            }

            val markSize = orbDiameter * 0.54f
            val scale = markSize / 91.25f
            canvas.save()
            canvas.translate(cx - markSize * 0.50f, cy - markSize * 0.51f)
            canvas.scale(scale, scale)
            canvas.translate(-20.25f, -8.5f)
            canvas.clipPath(GatewayPaths.bandContour.asAndroidPath())
            fillPaint.color = outerColor
            canvas.drawCircle(60f, 60f, 41f, fillPaint)
            fillPaint.color = middleColor
            canvas.drawCircle(60f, 60f, 29.5f, fillPaint)
            fillPaint.color = innerColor
            canvas.drawCircle(60f, 60f, 20.5f, fillPaint)
            fillPaint.color = outerColor
            canvas.drawRect(60f, 56.5f, 102f, 65f, fillPaint)
            canvas.restore()

            // 5. Golden 4-point star inside top-right quadrant (no self-rotation; gentle scale breath only while active)
            val starColor = when {
                isErr -> if (darkTheme) 0xFF6E7480.toInt() else 0xFFA4AAB5.toInt()
                else -> if (darkTheme) 0xFFF8BC34.toInt() else 0xFFE89F12.toInt()
            }
            val starScale = when {
                isGen -> 0.94f + breathPhase * 0.18f
                isStart -> 0.94f + breathPhase * 0.12f
                else -> 1f
            }
            val starR = orbDiameter * 0.115f * starScale
            val starX = cx + orbRadius * 0.45f
            val starY = cy - orbRadius * 0.44f
            GatewayPaths.fourPointStar(starX, starY, starR, 0.35f, starPath)
            fillPaint.color = starColor
            canvas.drawPath(starPath.asAndroidPath(), fillPaint)
        }

        private fun colorWithAlpha(color: Int, alphaFraction: Float): Int {
            val alpha = (alphaFraction.coerceIn(0f, 1f) * 255f).roundToInt()
            return (color and 0x00FFFFFF) or (alpha shl 24)
        }
    }

    companion object {
        private const val PREFS_NAME = "gggateway_overlay"
        private const val KEY_SIDE = "edge_side"
        private const val KEY_Y_FRACTION = "y_fraction"
        private const val IDLE_DOCK_DELAY_MS = 3_000L
    }

    private class StealthDotView(context: Context) : View(context) {
        override fun onDraw(canvas: Canvas) {
            // 10/255 (~3.9%) pixel alpha * 0.5 window alpha ≈ 2% effective neutral gray across the full surface.
            canvas.drawColor(0x0A808080)
        }
    }
}
