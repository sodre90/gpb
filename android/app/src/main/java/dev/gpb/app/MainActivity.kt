package dev.gpb.app

import android.os.Bundle
import android.view.WindowManager
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Surface
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import dev.gpb.app.state.AppViewModel
import dev.gpb.app.state.MainTab
import dev.gpb.app.ui.components.CertVerificationDialog
import dev.gpb.app.ui.components.DownloadProgressDialog
import dev.gpb.app.ui.components.UploadProgressDialog
import dev.gpb.app.ui.screens.LoginScreen
import dev.gpb.app.ui.screens.MainScaffold
import dev.gpb.app.ui.theme.GpbTheme

class MainActivity : ComponentActivity() {

    private val gpbApp: GpbApp
        get() = application as GpbApp

    private val viewModel: AppViewModel by viewModels {
        AppViewModel.Factory(gpbApp)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()

        setContent {
            GpbTheme {
                val state by viewModel.state.collectAsStateWithLifecycle()
                val downloadProgress by viewModel.downloadProgress.collectAsStateWithLifecycle()
                val lifecycleOwner = LocalLifecycleOwner.current

                // Clear decrypted vault memory cache & optionally auto-lock on background.
                DisposableEffect(lifecycleOwner) {
                    val observer = LifecycleEventObserver { _, event ->
                        if (event == Lifecycle.Event.ON_STOP && !isChangingConfigurations) {
                            viewModel.onAppBackgrounded()
                        } else if (event == Lifecycle.Event.ON_RESUME) {
                            viewModel.clearBackgroundAutoLockSuppression()
                        }
                    }
                    lifecycleOwner.lifecycle.addObserver(observer)
                    onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
                }

                // Block screenshots/recents preview on any Vault screen or Recovery Key screen.
                val shouldSecureWindow = state.flagSecureEnabled &&
                    (state.activeTab == MainTab.Vault || !state.recoveryKeyToShow.isNullOrBlank())

                SideEffect {
                    if (shouldSecureWindow) {
                        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
                    } else {
                        window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
                    }
                }

                LaunchedEffect(Unit) {
                    viewModel.toast.collect { msg ->
                        Toast.makeText(this@MainActivity, msg, Toast.LENGTH_SHORT).show()
                    }
                }

                Surface(modifier = Modifier.fillMaxSize()) {
                    when {
                        state.isCheckingSession -> {
                            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                                CircularProgressIndicator()
                            }
                        }
                        !state.isAuthenticated -> {
                            LoginScreen(
                                initialServerUrl = state.serverUrl,
                                loading = state.loginLoading,
                                errorMessage = state.loginError,
                                onServerUrlChange = { viewModel.updateServerUrl(it) },
                                onSignIn = { url, pw -> viewModel.login(url, pw) }
                            )
                        }
                        else -> {
                            MainScaffold(
                                app = gpbApp,
                                state = state,
                                viewModel = viewModel
                            )
                        }
                    }

                    state.certPrompt?.let { prompt ->
                        CertVerificationDialog(
                            prompt = prompt,
                            onTrustAndPin = { viewModel.trustAndPinCertificate(prompt) },
                            onDismiss = { viewModel.dismissCertPrompt() }
                        )
                    }

                    UploadProgressDialog(
                        progress = state.uploadProgress,
                        onCancel = { viewModel.cancelUpload() }
                    )

                    DownloadProgressDialog(
                        progress = downloadProgress,
                        onCancel = { viewModel.cancelDownload() },
                        onDismiss = { viewModel.dismissDownloadProgress() }
                    )
                }
            }
        }
    }
}
