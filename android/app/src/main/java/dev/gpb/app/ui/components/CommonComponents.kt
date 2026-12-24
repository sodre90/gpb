package dev.gpb.app.ui.components

import android.net.Uri
import androidx.annotation.OptIn
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.calculatePan
import androidx.compose.foundation.gestures.calculateZoom
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.AwaitPointerEventScope
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.PointerInputScope
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.input.pointer.positionChanged
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.media3.common.MediaItem
import androidx.media3.common.Player
import androidx.media3.common.util.UnstableApi
import androidx.media3.datasource.okhttp.OkHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.source.DefaultMediaSourceFactory
import androidx.media3.ui.PlayerView
import coil.ImageLoader
import coil.compose.SubcomposeAsyncImage
import coil.request.ImageRequest
import okhttp3.OkHttpClient
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Locale

fun formatBytes(bytes: Long): String {
    if (bytes < 0L) return "—"
    if (bytes < 1024L) return "$bytes B"
    val units = arrayOf("KB", "MB", "GB", "TB")
    var value = bytes.toDouble()
    var unitIdx = -1
    while (value >= 1024.0 && unitIdx < units.lastIndex) {
        value /= 1024.0
        unitIdx++
    }
    return if (value >= 100) {
        String.format(Locale.US, "%.0f %s", value, units[unitIdx])
    } else {
        String.format(Locale.US, "%.1f %s", value, units[unitIdx])
    }
}

fun formatCountdown(seconds: Int): String {
    val safe = seconds.coerceAtLeast(0)
    val mins = safe / 60
    val secs = safe % 60
    return String.format(Locale.US, "%d:%02d", mins, secs)
}

private val displayDateFmt = DateTimeFormatter.ofPattern("MMM d, yyyy · HH:mm", Locale.US)

fun formatTimestamp(iso: String?): String {
    if (iso.isNullOrBlank()) return "—"
    return try {
        Instant.parse(iso).atZone(ZoneId.systemDefault()).format(displayDateFmt)
    } catch (_: Exception) {
        iso
    }
}

/**
 * Vector emblem mirroring `internal/web/static/icon.svg` (blue-cyan gradient rounded square,
 * translucent white shield, camera body, lens, and flash dot).
 */
@Composable
fun GpbLogoMark(size: Dp = 72.dp, modifier: Modifier = Modifier) {
    Box(
        modifier = modifier
            .size(size)
            .clip(RoundedCornerShape(size * 0.23f))
            .background(
                Brush.linearGradient(
                    colors = listOf(Color(0xFF2563EB), Color(0xFF1D4ED8), Color(0xFF0EA5E9))
                )
            ),
        contentAlignment = Alignment.Center
    ) {
        Canvas(modifier = Modifier.fillMaxSize()) {
            val s = this.size.width / 512f
            val shield = Path().apply {
                moveTo(256f * s, 88f * s)
                lineTo(392f * s, 140f * s)
                lineTo(392f * s, 246f * s)
                cubicTo(392f * s, 338f * s, 334f * s, 404f * s, 256f * s, 430f * s)
                cubicTo(178f * s, 404f * s, 120f * s, 338f * s, 120f * s, 246f * s)
                lineTo(120f * s, 140f * s)
                close()
            }
            drawPath(shield, Color.White.copy(alpha = 0.14f))
            drawPath(
                shield,
                Color.White,
                style = Stroke(width = 24f * s, cap = StrokeCap.Round, join = StrokeJoin.Round)
            )
            drawRoundRect(
                color = Color.White.copy(alpha = 0.18f),
                topLeft = Offset(176f * s, 206f * s),
                size = Size(160f * s, 114f * s),
                cornerRadius = CornerRadius(22f * s, 22f * s)
            )
            drawRoundRect(
                color = Color.White,
                topLeft = Offset(176f * s, 206f * s),
                size = Size(160f * s, 114f * s),
                cornerRadius = CornerRadius(22f * s, 22f * s),
                style = Stroke(width = 20f * s)
            )
            val bump = Path().apply {
                moveTo(214f * s, 206f * s)
                lineTo(230f * s, 180f * s)
                lineTo(282f * s, 180f * s)
                lineTo(298f * s, 206f * s)
            }
            drawPath(
                bump,
                Color.White,
                style = Stroke(width = 18f * s, cap = StrokeCap.Round, join = StrokeJoin.Round)
            )
            drawCircle(
                color = Color(0xFF2563EB).copy(alpha = 0.55f),
                radius = 32f * s,
                center = Offset(256f * s, 263f * s)
            )
            drawCircle(
                color = Color.White,
                radius = 32f * s,
                center = Offset(256f * s, 263f * s),
                style = Stroke(width = 18f * s)
            )
            drawCircle(
                color = Color.White,
                radius = 9f * s,
                center = Offset(304f * s, 236f * s)
            )
        }
    }
}

private const val DOUBLE_TAP_ZOOM = 2.6f
private const val TOO_LITTLE_ZOOM_TO_NOTICE = 1.1f

// detectTransformGestures would do this, but it takes one-finger drags as well, and the pager around
// a picture that is not zoomed in needs those to go to the next one.
private suspend fun PointerInputScope.detectZoomAndPan(
    isZoomedIn: () -> Boolean,
    onGesture: (pan: Offset, zoom: Float) -> Unit,
    onRelease: () -> Unit
) = awaitEachGesture {
    var dragged = Offset.Zero

    awaitFirstDown(requireUnconsumed = false)
    do {
        val event = awaitPointerEvent()
        val isPinching = event.changes.count { it.pressed } > 1
        if (isZoomedIn()) dragged += event.calculatePan()
        val isPanning = isZoomedIn() && dragged.getDistance() >= viewConfiguration.touchSlop

        if (isPinching || isPanning) {
            onGesture(event.calculatePan(), event.calculateZoom())
            event.changes.filter { it.positionChanged() }.forEach { it.consume() }
        }
        val isPageTurning = !isPinching && !isPanning && isConsumedByThePager()
    } while (!isPageTurning && event.changes.any { it.pressed })
    onRelease()
}

private suspend fun AwaitPointerEventScope.isConsumedByThePager() =
    awaitPointerEvent(PointerEventPass.Final).changes.any { it.isConsumed }

@Composable
fun ZoomableImage(
    imageUrl: String,
    contentDescription: String?,
    imageLoader: ImageLoader,
    modifier: Modifier = Modifier,
    onSingleTap: (() -> Unit)? = null
) {
    val context = LocalContext.current
    var scale by remember(imageUrl) { mutableFloatStateOf(1f) }
    var offset by remember(imageUrl) { mutableStateOf(Offset.Zero) }

    fun showWhole() {
        scale = 1f
        offset = Offset.Zero
    }

    Box(
        modifier = modifier
            .fillMaxSize()
            .pointerInput(imageUrl) {
                detectTapGestures(
                    onTap = { onSingleTap?.invoke() },
                    onDoubleTap = {
                        if (scale > 1f) showWhole() else scale = DOUBLE_TAP_ZOOM
                    }
                )
            }
            .pointerInput(imageUrl) {
                detectZoomAndPan(
                    isZoomedIn = { scale > 1f },
                    onGesture = { pan, zoom ->
                        scale = (scale * zoom).coerceIn(1f, 5f)
                        val maxOffsetX = (size.width * (scale - 1f)) / 2f
                        val maxOffsetY = (size.height * (scale - 1f)) / 2f
                        offset = Offset(
                            x = (offset.x + pan.x).coerceIn(-maxOffsetX, maxOffsetX),
                            y = (offset.y + pan.y).coerceIn(-maxOffsetY, maxOffsetY)
                        )
                    },
                    onRelease = { if (scale < TOO_LITTLE_ZOOM_TO_NOTICE) showWhole() }
                )
            },
        contentAlignment = Alignment.Center
    ) {
        SubcomposeAsyncImage(
            model = ImageRequest.Builder(context)
                .data(imageUrl)
                .crossfade(false)
                .build(),
            imageLoader = imageLoader,
            contentDescription = contentDescription,
            contentScale = ContentScale.Fit,
            loading = {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator(color = Color.White.copy(alpha = 0.85f))
                }
            },
            modifier = Modifier
                .fillMaxSize()
                .graphicsLayer {
                    scaleX = scale
                    scaleY = scale
                    translationX = offset.x
                    translationY = offset.y
                }
        )
    }
}

@OptIn(UnstableApi::class)
@Composable
fun AuthenticatedVideoPlayer(
    videoUrl: String,
    okHttpClient: OkHttpClient,
    isActive: Boolean,
    modifier: Modifier = Modifier
) {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val player = remember(videoUrl, okHttpClient) {
        val dataSourceFactory = OkHttpDataSource.Factory(okHttpClient)
        ExoPlayer.Builder(context)
            .setMediaSourceFactory(DefaultMediaSourceFactory(dataSourceFactory))
            .build()
            .apply {
                setMediaItem(MediaItem.fromUri(Uri.parse(videoUrl)))
                repeatMode = Player.REPEAT_MODE_OFF
                playWhenReady = false
            }
    }

    DisposableEffect(player, isActive) {
        if (isActive) {
            if (player.playbackState == Player.STATE_IDLE) {
                player.prepare()
            }
            player.playWhenReady = true
        } else {
            player.playWhenReady = false
            player.pause()
        }
        onDispose {}
    }

    DisposableEffect(player, lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) {
                player.pause()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose {
            lifecycleOwner.lifecycle.removeObserver(observer)
        }
    }

    DisposableEffect(player) {
        onDispose {
            player.release()
        }
    }

    AndroidView(
        factory = { ctx ->
            PlayerView(ctx).apply {
                this.player = player
                useController = true
            }
        },
        update = { view ->
            view.player = player
        },
        modifier = modifier.fillMaxSize()
    )
}

private const val CELLS_LEFT_WHEN_LOADING_MORE = 15

/** Asks for the next page each time the grid is scrolled close to the last cell loaded so far. */
@Composable
fun LoadMoreNearTheEnd(
    gridState: LazyGridState,
    loadedCount: Int,
    hasMore: Boolean,
    firstPageLoading: Boolean,
    onLoadMore: () -> Unit
) {
    val nearTheEnd by remember(gridState, loadedCount) {
        derivedStateOf {
            val lastVisible = gridState.layoutInfo.visibleItemsInfo.lastOrNull()?.index ?: 0
            loadedCount > 0 && lastVisible >= loadedCount - CELLS_LEFT_WHEN_LOADING_MORE
        }
    }
    LaunchedEffect(nearTheEnd, loadedCount, hasMore, firstPageLoading) {
        if (nearTheEnd && hasMore && !firstPageLoading) onLoadMore()
    }
}
