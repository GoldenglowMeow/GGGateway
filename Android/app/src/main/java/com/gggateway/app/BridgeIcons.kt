package com.gggateway.app

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathFillType
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.addPathNodes
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.unit.dp

internal object BridgeIcons {
    // All symbols use a 24-unit grid. Navigation has a heavier silhouette than inline actions.
    private const val ring = "M21.5 12a9.5 9.5 0 1 1-19 0a9.5 9.5 0 1 1 19 0Z"
    private const val panel = "M5.5 4.25H18.5Q21.75 4.25 21.75 7.5V16.5Q21.75 19.75 18.5 19.75H5.5Q2.25 19.75 2.25 16.5V7.5Q2.25 4.25 5.5 4.25Z"

    val Overview by symbol("Overview",
        line = "M21.6 12a9.6 9.6 0 1 1-19.2 0a9.6 9.6 0 1 1 19.2 0Z", weight = 2.45f,
        fill = "M7.05 12a1.14 1.14 0 1 1-2.28 0 1.14 1.14 0 1 1 2.28 0Z" +
            "M8.84 7.73a1.14 1.14 0 1 1-2.28 0 1.14 1.14 0 1 1 2.28 0Z" +
            "M13.14 5.95a1.14 1.14 0 1 1-2.28 0 1.14 1.14 0 1 1 2.28 0Z" +
            "M19.23 12a1.14 1.14 0 1 1-2.28 0 1.14 1.14 0 1 1 2.28 0Z" +
            "M16.4 6.85Q17.3 6.15 17 7.3L14.1 15.2A2.34 2.34 0 1 1 10.1 12.9Z")
    val Accounts by symbol("Accounts", fill =
        "M11.5 7.65a3.75 4.12 0 1 1-7.5 0a3.75 4.12 0 1 1 7.5 0Z" +
        "M.65 18.6C.65 15.5 3.9 13.35 7.75 13.35S14.85 15.5 14.85 18.6Q14.85 20.25 12.85 20.25H2.65Q.65 20.25 .65 18.6Z" +
        "M19.95 8.15a3.4 3.73 0 1 1-6.8 0a3.4 3.73 0 1 1 6.8 0Z" +
        "M14.2 13.78C18.15 12.6 23.35 14.52 23.35 18.65Q23.35 20.25 21.48 20.25H16.05C16.97 18.02 15.96 15.44 14.2 13.78Z")
    val Records by symbol("Records", fill =
        "M5 3.4H19Q22.75 3.4 22.75 7.15V16.85Q22.75 20.6 19 20.6H5Q1.25 20.6 1.25 16.85V7.15Q1.25 3.4 5 3.4Z" +
        "M7.2 8a1.12 1.12 0 1 1-2.24 0 1.12 1.12 0 1 1 2.24 0ZM10 7.08H18a.92 .92 0 0 1 0 1.84H10a.92 .92 0 0 1 0-1.84Z" +
        "M7.2 12a1.12 1.12 0 1 1-2.24 0 1.12 1.12 0 1 1 2.24 0ZM10 11.08H18a.92 .92 0 0 1 0 1.84H10a.92 .92 0 0 1 0-1.84Z" +
        "M7.2 16a1.12 1.12 0 1 1-2.24 0 1.12 1.12 0 1 1 2.24 0ZM10 15.08H15.75a.92 .92 0 0 1 0 1.84H10" +
            "a.92 .92 0 0 1 0-1.84Z")
    val Settings by symbol("Settings", fill =
        "M11 1.25H13Q13.85 1.25 14.02 2.1L14.4 3.9Q15.18 4.13 16 4.6L17.6 3.56Q18.3 3.11 18.94 3.75L20.25 5.06" +
            "Q20.89 5.7 20.44 6.4L19.4 8Q19.87 8.82 20.1 9.6L21.9 9.98Q22.75 10.15 22.75 11V13" +
            "Q22.75 13.85 21.9 14.02L20.1 14.4Q19.87 15.18 19.4 16L20.44 17.6Q20.89 18.3 20.25 18.94L18.94 20.25" +
            "Q18.3 20.89 17.6 20.44L16 19.4Q15.18 19.87 14.4 20.1L14.02 21.9Q13.85 22.75 13 22.75H11" +
            "Q10.15 22.75 9.98 21.9L9.6 20.1Q8.82 19.87 8 19.4L6.4 20.44Q5.7 20.89 5.06 20.25L3.75 18.94" +
            "Q3.11 18.3 3.56 17.6L4.6 16Q4.13 15.18 3.9 14.4L2.1 14.02Q1.25 13.85 1.25 13V11Q1.25 10.15 2.1 9.98" +
            "L3.9 9.6Q4.13 8.82 4.6 8L3.56 6.4Q3.11 5.7 3.75 5.06L5.06 3.75Q5.7 3.11 6.4 3.56L8 4.6" +
            "Q8.82 4.13 9.6 3.9L9.98 2.1Q10.15 1.25 11 1.25Z" +
        "M15.94 12a3.94 3.94 0 1 1-7.88 0 3.94 3.94 0 1 1 7.88 0Z")

    val Chevron by symbol("Chevron", "M8.25 5L15.25 12L8.25 19", weight = 2.25f, mirror = true)
    val Up by symbol("Up", "M5 15.5L12 8.5L19 15.5", weight = 2.2f)
    val Down by symbol("Down", "M5 8.5L12 15.5L19 8.5", weight = 2.2f)
    val Select by symbol("Select", "M5.5 9.5L12 3L18.5 9.5M5.5 14.5L12 21L18.5 14.5", weight = 2.25f)
    val Key by symbol("Key", "M21 8a6 6 0 1 0-11.4 2.5L2 18v4h4v-3h3v-3l3-3A6 6 0 0 0 21 8ZM16 7h1")
    val Plus by symbol("Plus", "M12 4V20M4 12H20", weight = 2f)
    val Minus by symbol("Minus", "M4 12H20", weight = 2f)
    val Close by symbol("Close", "M5.7 5.7L18.3 18.3M18.3 5.7L5.7 18.3", weight = 2.1f)
    val Check by symbol("Check", "M4 12.6L9.3 18L20 6", weight = 2.15f)
    val CheckCircle by symbol("CheckCircle", ring + "M7.6 12.1L10.7 15.3L16.75 8.8")
    val More by symbol("More", "M4.8 12h.05M12 12h.05M19.2 12h.05", 3.75f)
    val Reorder by symbol("Reorder", "M3 6.5H21M3 12H21M3 17.5H21", 2f)
    val Play by symbol("Play", fill = "M6 4.55Q6 1.95 8.3 3.3L20.1 10.45Q22.6 12 20.1 13.55L8.3 20.7Q6 22.05 6 19.45Z")
    val Search by symbol("Search", "M17.3 10a7.3 7.3 0 1 1-14.6 0 7.3 7.3 0 1 1 14.6 0ZM15.3 15.3L21.2 21.2", 1.95f)
    val Filter by symbol("Filter", "M2.5 6H21.5M6 12H18M9.5 18H14.5", 2f)
    val Trash by symbol("Trash", "M3.3 5.85H20.7M8.5 5.85V4Q8.5 2.35 10.3 2.35H13.7Q15.5 2.35 15.5 4V5.85" +
        "M5.25 6L6.05 19.25Q6.2 21.45 8.45 21.45H15.55Q17.8 21.45 17.95 19.25L18.75 6M10 9.55L10.25 17.55" +
            "M14 9.55L13.75 17.55")
    val Copy by symbol("Copy", "M10 7.5H14.3L19.75 12.95V19.3Q19.75 21.75 17.3 21.75H10Q7.55 21.75 7.55 19.3V10Q7.55 7.5 10 7.5Z" +
        "M14.25 7.8V11.2Q14.25 13 16.05 13H19.5M7.3 16.5H6Q3.5 16.5 3.5 14V4.8Q3.5 2.25 6 2.25H10.25L15.55 7.55" +
            "M10.25 2.6V5.95Q10.25 7.5 11.8 7.5")
    val Export by symbol("Export", "M12 15V2.4M7.85 6.5L12 2.35L16.15 6.5M7.5 9.3H6.1Q3.7 9.3 3.7 11.7V19Q3.7 21.4 6.1 21.4H17.9" +
            "Q20.3 21.4 20.3 19V11.7Q20.3 9.3 17.9 9.3H16.5")
    val Import by symbol("Import", "M12 2.75V15.25M7.6 10.85L12 15.25L16.4 10.85M3.25 13.5V18Q3.25 20.75 6 20.75H18Q20.75 20.75 20.75 18V13.5")
    val Inbox by symbol("Inbox", "M2 12L5 5.5Q5.65 4.25 7 4.25H17Q18.35 4.25 19 5.5L22 12V17.25Q22 19.75 19.5 19.75H4.5Q2 19.75 2 17.25Z" +
            "M2.5 12H8Q9.25 15 12 15T16 12H21.5")
    val Clock by symbol("Clock", ring + "M12 6.3V12L15.7 14.4")
    val PauseCircle by symbol("PauseCircle", ring + "M9.75 8.5V15.5M14.25 8.5V15.5")
    val AlertCircle by symbol("AlertCircle", ring + "M12 6.7V12.7M12 16.65V16.8")
    val Warning by symbol("Warning", "M10.2 4.05Q12 1.15 13.8 4.05L21.5 17.85Q23.1 20.8 19.6 20.8H4.4Q.9 20.8 2.5 17.85ZM12 9V13.6M12 17V17.1")
    val InfoCircle by symbol("InfoCircle", ring + "M10.65 11.15H12.15V16.7M10.6 16.7H13.9M12 7.45V7.65")
    val Refresh by symbol("Refresh", "M20.75 2.6V8.1H15.25M20.45 7.95A9.1 9.1 0 1 0 21 14.5")
    val RoundRobin by symbol("RoundRobin", "M2.2 9a9.8 9.8 0 0 1 16.6-3L21.3 9M21.3 4v5h-5M21.8 15a9.8 9.8 0 0 1-16.6 3L2.7 15M2.7 20v-5h5")
    val Priority by symbol("Priority", "M12 2.5V16.5M6.5 11L12 16.5L17.5 11M4 21H20")
    val Swap by symbol("Swap", "M20.5 7H3.5M8 2.5L3.5 7L8 11.5M3.5 17H20.5M16 12.5L20.5 17L16 21.5")
    val Mail by symbol("Mail", "M5.15 4.65H18.85Q22 4.65 22 7.8V16.2Q22 19.35 18.85 19.35H5.15Q2 19.35 2 16.2V7.8Q2 4.65 5.15 4.65Z" +
            "M2.9 6.25L10.2 12.1Q12 13.5 13.8 12.1L21.1 6.25")
    val Visible by symbol("Visible", "M1.65 12C3.85 7.8 7.25 5.2 12 5.2S20.15 7.8 22.35 12C20.15 16.2 16.75 18.8 12 18.8S3.85 16.2 1.65 12Z" +
            "M15.3 12a3.3 3.3 0 1 1-6.6 0 3.3 3.3 0 1 1 6.6 0Z")
    val Hidden by symbol("Hidden", "M3 3L21 21M9.5 5.48Q10.7 5.2 12 5.2C16.75 5.2 20.15 7.8 22.35 12Q21.22 14.1 19.55 15.65M16.6 17.87" +
            "Q14.65 18.8 12 18.8C7.25 18.8 3.85 16.2 1.65 12Q3.05 9.3 5.85 7.15M9.1 10.4A3.3 3.3 0 0 0 13.6 14.9" +
            "M13.45 9.05A3.3 3.3 0 0 1 14.95 10.55")
    val Person by symbol("Person", "M15.9 7.3a3.9 4.35 0 1 1-7.8 0 3.9 4.35 0 1 1 7.8 0ZM4.05 19.6C4.05 16.45 7.55 14.25 12 14.25" +
            "S19.95 16.45 19.95 19.6Q19.95 21 18.35 21H5.65Q4.05 21 4.05 19.6Z")
    val PersonCircle by symbol("PersonCircle", ring + "M15 9.5a3 3.25 0 1 1-6 0 3 3.25 0 1 1 6 0ZM5.25 18.5C6.5 13.1 17.5 13.1 18.75 18.5")
    val AddPerson by symbol("AddPerson", "M13.2 7.25a3.8 4.25 0 1 1-7.6 0 3.8 4.25 0 1 1 7.6 0ZM2 19.15C2 16.25 5 14.25 9.4 14.25" +
            "S16.8 16.25 16.8 19.15Q16.8 20.5 15.3 20.5H3.5Q2 20.5 2 19.15ZM19.4 5.6V11.6M16.4 8.6H22.4")
    val Processor by symbol("Processor", "M7.4 4.75H16.6Q19.25 4.75 19.25 7.4V16.6Q19.25 19.25 16.6 19.25H7.4Q4.75 19.25 4.75 16.6V7.4Q4.75 4.75 7.4 4.75Z" +
        "M9 9H15V15H9ZM8 2V4.5M12 2V4.5M16 2V4.5M8 19.5V22M12 19.5V22M16 19.5V22M2 8H4.5M2 12H4.5M2 16H4.5" +
            "M19.5 8H22M19.5 12H22M19.5 16H22", 1.55f)
    val Server by symbol("Server", panel + "M2.25 9.4H21.75M2.25 14.6H21.75M17.9 6.8h.1M17.9 12h.1M17.9 17.2h.1", 1.55f)
    val MoonStars by symbol("MoonStars", "M20.65 14.75A9.33 9.33 0 1 1 9.8 3.28A8.42 8.42 0 0 0 20.65 14.75Z", 1.65f,
        fill = "M16.4 1.5Q17 5.5 20.55 5.95Q17 6.35 16.4 10.35Q15.8 6.35 12.25 5.95Q15.8 5.5 16.4 1.5ZM20.65 8.1" +
            "Q21.1 10.2 22.95 10.65Q21.1 11.1 20.65 13.2Q20.2 11.1 18.35 10.65Q20.2 10.2 20.65 8.1Z")
    val Bolt by symbol("Bolt", "M14.2 2L5.4 13.2Q4.9 14 6 14H11.4L9.85 21.4Q9.7 22.3 10.45 21.45L18.6 10.8Q19.1 10 18 10H12.6L14.2 2Z")
    val Chart by symbol("Chart", "M3 20V12Q3 10.6 4.4 10.6H6Q7.4 10.6 7.4 12V20ZM9.8 20V7.8Q9.8 6.4 11.2 6.4H12.8Q14.2 6.4 14.2 7.8V20Z" +
            "M16.6 20V4.4Q16.6 3 18 3H19.6Q21 3 21 4.4V20Z", 1.55f)
    val ListDoc by symbol("ListDoc", panel + "M6.45 8.3h.1M6.45 12h.1M6.45 15.7h.1M9.8 8.3H17.65M9.8 12H17.65M9.8 15.7H16", 1.55f)
    val Terminal by symbol("Terminal", panel + "M6.1 8.7L9.65 12L6.1 15.3M12.1 15.3H17.45", 1.65f)
    val Paintbrush by symbol("Paintbrush", "M5.35 10.55L13.6 2.3Q14.45 1.45 15.3 2.3L21.7 8.7Q22.55 9.55 21.7 10.4L13.45 18.65L5.35 10.55ZM8.1 7.8L16.2 15.9" +
        "M7.9 13.1L2.95 17.1Q.6 19.15 2.8 21.2Q4.85 23.4 6.9 21.05L10.9 16.1M11.65 4.5L14 6.85", 1.6f)
    val Globe by symbol("Globe", ring + "M2.6 12H21.4M3.9 7.15Q12 8.9 20.1 7.15M3.9 16.85Q12 15.1 20.1 16.85M12 2.7C6.55 6.35 6.55 17.65 12 21.3" +
            "C17.45 17.65 17.45 6.35 12 2.7Z", 1.45f)
    val Browser by symbol("Browser", panel + "M2.5 8.75H21.5M5.7 6.5H5.8M8.55 6.5H8.65", 1.6f)
    val Signature by symbol("Signature", "M2.3 17.7C7.85 15.6 14.45 2.1 10 3.8C6.6 5.1 3.5 20.25 8.2 18.6C11 17.6 14.35 9.1 13.1 12.7" +
            "S12.7 18.4 15.25 15.6S17.5 13.75 18 15Q18.55 16.25 22 14.3")
    val Append by symbol("Append", "M3 5H21M3 10.5H17M3 16H9M16.5 13V21M12.5 17H20.5")
    val Tools by symbol("Tools", "M15.9 3.1A5.85 5.85 0 0 0 9.4 10.2L3.4 16.2A3.1 3.1 0 0 0 7.8 20.6L13.8 14.6A5.85 5.85 0 0 0 20.9 8.1" +
            "L17.3 11.1L13.9 10.1L12.9 6.7ZM5.45 18.5h.1")
    val ShieldCheck by symbol("ShieldCheck", "M12 2.25Q16.5 4.7 20 5V11.1Q20 17.5 12 21.75Q4 17.5 4 11.1V5Q7.5 4.7 12 2.25ZM8.1 11.7L11 14.6L16.3 9")
    val ClearCooldown by symbol("ClearCooldown", "M3 2.9L21 21M9.6 5.2Q9.7 3.5 9.4 2Q14.3 4.5 15.7 10.4Q17.65 9.1 17.7 7.5Q21.7 12.45 19.4 17M16.4 20.2" +
            "C9.15 24.5 1.15 17.6 5.05 10.85L7 8.1M10 19.4Q8.2 17.7 10.25 14.6")
    val Skip by symbol("Skip", "M5 5L15 12L5 19ZM19 5V19")

    private fun symbol(
        name: String, line: String? = null, weight: Float = 1.75f,
        fill: String? = null, mirror: Boolean = false,
    ): Lazy<ImageVector> = lazy {
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f, autoMirror = mirror).apply {
            if (fill != null) addPath(addPathNodes(fill), pathFillType = PathFillType.EvenOdd, fill = SolidColor(Color.Black))
            if (line != null) addPath(addPathNodes(line), stroke = SolidColor(Color.Black), strokeLineWidth = weight,
                strokeLineCap = StrokeCap.Round, strokeLineJoin = StrokeJoin.Round)
        }.build()
    }

    val GitHub by lazy {
        ImageVector.Builder(
            name = "GitHub",
            defaultWidth = 24.dp,
            defaultHeight = 24.dp,
            viewportWidth = 24f,
            viewportHeight = 24f,
        ).apply {
            path(fill = SolidColor(Color.Black)) {
                moveTo(12.000f, 0.297f)
                curveTo(5.370f, 0.297f, 0.000f, 5.670f, 0.000f, 12.297f)
                curveTo(0.000f, 17.600f, 3.438f, 22.097f, 8.205f, 23.682f)
                curveTo(8.805f, 23.795f, 9.025f, 23.424f, 9.025f, 23.105f)
                curveTo(9.025f, 22.820f, 9.015f, 22.065f, 9.010f, 21.065f)
                curveTo(5.672f, 21.789f, 4.968f, 19.455f, 4.968f, 19.455f)
                curveTo(4.422f, 18.070f, 3.633f, 17.700f, 3.633f, 17.700f)
                curveTo(2.546f, 16.956f, 3.717f, 16.971f, 3.717f, 16.971f)
                curveTo(4.922f, 17.055f, 5.555f, 18.207f, 5.555f, 18.207f)
                curveTo(6.625f, 20.042f, 8.364f, 19.512f, 9.050f, 19.205f)
                curveTo(9.158f, 18.429f, 9.467f, 17.900f, 9.810f, 17.600f)
                curveTo(7.145f, 17.300f, 4.344f, 16.268f, 4.344f, 11.670f)
                curveTo(4.344f, 10.360f, 4.809f, 9.290f, 5.579f, 8.450f)
                curveTo(5.444f, 8.147f, 5.039f, 6.927f, 5.684f, 5.274f)
                curveTo(5.684f, 5.274f, 6.689f, 4.952f, 8.984f, 6.504f)
                curveTo(9.944f, 6.237f, 10.964f, 6.105f, 11.984f, 6.099f)
                curveTo(13.004f, 6.105f, 14.024f, 6.237f, 14.984f, 6.504f)
                curveTo(17.264f, 4.952f, 18.269f, 5.274f, 18.269f, 5.274f)
                curveTo(18.914f, 6.927f, 18.509f, 8.147f, 18.389f, 8.450f)
                curveTo(19.154f, 9.290f, 19.619f, 10.360f, 19.619f, 11.670f)
                curveTo(19.619f, 16.280f, 16.814f, 17.295f, 14.144f, 17.590f)
                curveTo(14.564f, 17.950f, 14.954f, 18.686f, 14.954f, 19.810f)
                curveTo(14.954f, 21.416f, 14.939f, 22.706f, 14.939f, 23.096f)
                curveTo(14.939f, 23.411f, 15.149f, 23.786f, 15.764f, 23.666f)
                curveTo(20.565f, 22.092f, 24.000f, 17.592f, 24.000f, 12.297f)
                curveTo(24.000f, 5.670f, 18.627f, 0.297f, 12.000f, 0.297f)
                close()
            }
        }.build()
    }
}
