package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ComposerOperationException
import persona.core.contracts.api.MessageTransport
import persona.spacepro.R
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoAttachmentReducer
import persona.spacepro.photo.PhotoCaptureActivity
import persona.spacepro.photo.PhotoEvent
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.photo.PhotoMessage
import persona.spacepro.photo.PhotoSizingPolicy
import persona.spacepro.photo.PhotoStager
import persona.spacepro.photo.PhotoState
import java.io.File
import java.util.UUID

internal fun Map<SessionKey, List<PendingPhoto>>.withPhotos(
    sessionKey: SessionKey,
    photos: List<PendingPhoto>,
): Map<SessionKey, List<PendingPhoto>> = if (photos.isEmpty()) this - sessionKey else this + (sessionKey to photos)

/**
 * Coordinates headset camera capture, JPEG staging, attachment upload with connection-ready grace window,
 * failed-tile retry/removal, and stale capture file cleanup.
 */
internal class SpatialPhotoCoordinator(
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val activeScopeProvider: () -> CoroutineScope?,
    private val activeHubScopeProvider: () -> HubScope?,
    private val activeComposerProvider: () -> ChatComposerService?,
    private val activeImageLimitsProvider: () -> ImageLimitsTable,
    private val hubStorageLock: Any = Any(),
    private val currentGenLocked: () -> Long = { 0L },
    private val deferredRestorePhotosProvider: () -> List<PendingPhoto> = { emptyList() },
    private val onPendingPhotosRemovedLocked: (SessionKey) -> Unit = {},
    private val onComposerPhotosMutatedLocked: (SessionKey) -> Unit = {},
    private val onComposerGenerationBumpedLocked: (SessionKey) -> Unit = {},
) {
    /** Photo-only stand-in words in the app's language, refreshed whenever a photo is attached. */
    @Volatile
    var photoOnlyWords: String = PhotoMessage.ENGLISH_PHOTO_ONLY

    /** Turns a capture into the JPEG that goes up; replaced in tests, which cannot decode images. */
    var photoStager: suspend (File, ImageLimits) -> File = PhotoStager::stage

    /**
     * Same-pairing recovery photo ownership transfer (`P1-01(R22)`): maps transferred `photoId` to the
     * hub generation it was transferred from so cancelled pre-recovery workers never delete files
     * whose ownership moved to the replacement hub connection. Guarded by [hubStorageLock].
     */
    private val transferredPhotoFromGen = HashMap<String, Long>()
    /**
     * Durable per-capture-attempt staging barrier (`P1-04(R25)`, `P2-01(R25)`): survives across
     * multiple consecutive same-pairing recoveries and cancelled intermediate wait jobs, and is
     * consumed ONLY inside the locked transition that commits `PhotoEvent.Staged` (`Uploading`)!
     */
    private class StagingAttemptBarrier(
        val attemptId: Long,
        var stagerClaimed: Boolean = false,
        var completedStagedPath: String? = null,
        var stagerDone: CompletableDeferred<Unit>? = null,
    )
    private var nextCaptureAttemptId: Long = 0L
    private val captureAttemptByPhotoId = HashMap<String, Long>()
    private val stagingBarrierByPhotoId = HashMap<String, StagingAttemptBarrier>()

    internal class PreparedPhotoRecovery(
        val normalizedPendingPhotos: Map<SessionKey, List<PendingPhoto>>,
        val stagingToResume: List<Triple<SessionKey, String, File>>,
        val uploadsToResume: List<Triple<SessionKey, String, File>>,
        val promotedGenerationIncrements: Map<SessionKey, Int> = emptyMap(),
    ) {
        override fun toString(): String =
            "PreparedPhotoRecovery(sessions=${normalizedPendingPhotos.size}, stagingToResume=${stagingToResume.size}, uploadsToResume=${uploadsToResume.size})"
    }

    /** Records ownership transfer of [photoIds] from [fromHubGen] BEFORE old hub workers are cancelled (`P1-01(R22)`). Caller MUST hold [hubStorageLock]. */
    internal fun markPhotosTransferredLocked(fromHubGen: Long, photoIds: Set<String>) {
        if (photoIds.isEmpty()) {
            transferredPhotoFromGen.clear()
            return
        }
        transferredPhotoFromGen.keys.retainAll(photoIds)
        for (id in photoIds) {
            val prev = transferredPhotoFromGen[id]
            transferredPhotoFromGen[id] = if (prev != null) maxOf(prev, fromHubGen) else fromHubGen
        }
    }

    /** Returns true when [photoId] from [workerHubGen] was transferred to a replacement same-pairing hub (`P1-01(R22)`). Caller MUST hold [hubStorageLock]. */
    internal fun isPhotoTransferredLocked(photoId: String, workerHubGen: Long): Boolean {
        val transferredGen = transferredPhotoFromGen[photoId] ?: return false
        return workerHubGen <= transferredGen
    }

    /** Clears transferred photo ownership tracking on non-recovery teardown. Caller MUST hold [hubStorageLock]. */
    internal fun clearTransferredPhotosLocked() {
        transferredPhotoFromGen.clear()
        stagingBarrierByPhotoId.clear()
        captureAttemptByPhotoId.clear()
    }

    /** Retires attempt & barrier bookkeeping for [photoId] when [attemptId] matches (or unconditionally when null). Caller MUST hold [hubStorageLock]. */
    private fun retireAttemptLocked(photoId: String, expectedAttemptId: Long? = null) {
        if (expectedAttemptId == null || captureAttemptByPhotoId[photoId] == expectedAttemptId) {
            captureAttemptByPhotoId.remove(photoId)
        }
        if (expectedAttemptId == null || stagingBarrierByPhotoId[photoId]?.attemptId == expectedAttemptId) {
            stagingBarrierByPhotoId.remove(photoId)
        }
    }

    /**
     * Normalizes recovered pending photos across same-pairing reconnection (`P1-01(R22)`):
     * - `Staging` resumes staging from its retained capture file (or promotes to `Uploading` if the staged JPEG already exists);
     * - `Uploading` resumes uploading its retained staged JPEG (or normalizes to retryable `UploadOffline` if absent);
     * - `Capturing` normalizes to retryable `CaptureFailed` so the composer is never stranded permanently busy.
     * Caller MUST hold [hubStorageLock].
     */
    internal fun preparePhotoRecoveryLocked(
        rawPendingPhotos: Map<SessionKey, List<PendingPhoto>>,
    ): PreparedPhotoRecovery {
        if (rawPendingPhotos.isEmpty()) {
            return PreparedPhotoRecovery(emptyMap(), emptyList(), emptyList())
        }
        val normalized = LinkedHashMap<SessionKey, List<PendingPhoto>>(rawPendingPhotos.size)
        val stagingToResume = ArrayList<Triple<SessionKey, String, File>>()
        val uploadsToResume = ArrayList<Triple<SessionKey, String, File>>()
        val promotedIncrements = HashMap<SessionKey, Int>()
        for ((sessionKey, list) in rawPendingPhotos) {
            if (list.isEmpty()) continue
            val nextList = list.map { photo ->
                when (photo.state) {
                    is PhotoState.Ready, is PhotoState.Failed -> photo
                    PhotoState.Capturing -> photo.copy(
                        localPath = "",
                        state = PhotoState.Failed(PhotoFailure.CaptureFailed, retryable = true),
                    )
                    PhotoState.Staging -> {
                        val src = photo.localPath.takeIf(String::isNotBlank)?.let(::File)
                        val attemptId = captureAttemptByPhotoId[photo.id]
                        val barrier = stagingBarrierByPhotoId[photo.id]?.takeIf {
                            attemptId != null && it.attemptId == attemptId
                        }
                        val completed = barrier?.completedStagedPath?.let(::File)?.takeIf(File::exists)
                        // P1-04(R25): Treat any active stager barrier (`stagerDone != null && !isCompleted`)
                        // as outstanding across arbitrarily many consecutive recoveries and cancelled waiters!
                        val stagerOutstanding = barrier?.stagerDone?.let { !it.isCompleted } == true
                        when {
                            completed != null && !stagerOutstanding -> {
                                // P2-03(R27): Advance composer edit bookkeeping identically to `Event.Staged`
                                // so a late receipt for a previously restored text-only submission never erases
                                // a caption after recovery directly promotes a completed staged JPEG!
                                retireAttemptLocked(photo.id, attemptId)
                                onComposerPhotosMutatedLocked(sessionKey)
                                promotedIncrements[sessionKey] = (promotedIncrements[sessionKey] ?: 0) + 1
                                uploadsToResume.add(Triple(sessionKey, photo.id, completed))
                                photo.copy(localPath = completed.absolutePath, state = PhotoState.Uploading)
                            }
                            stagerOutstanding || completed != null || (src != null && src.exists()) -> {
                                stagingToResume.add(Triple(sessionKey, photo.id, src ?: File("")))
                                photo
                            }
                            else -> {
                                retireAttemptLocked(photo.id)
                                photo.copy(
                                    localPath = "",
                                    state = PhotoState.Failed(PhotoFailure.CaptureFailed, retryable = true),
                                )
                            }
                        }
                    }
                    PhotoState.Uploading -> {
                        val staged = photo.localPath.takeIf(String::isNotBlank)?.let(::File)
                        if (staged != null && staged.exists()) {
                            uploadsToResume.add(Triple(sessionKey, photo.id, staged))
                            photo
                        } else {
                            // P2-04(R23): Clear nonexistent path and mark retryable CaptureFailed so Retry
                            // reopens the camera instead of looping on a permanently missing upload file!
                            photo.copy(
                                localPath = "",
                                state = PhotoState.Failed(PhotoFailure.CaptureFailed, retryable = true),
                            )
                        }
                    }
                }
            }
            if (nextList.isNotEmpty()) {
                normalized[sessionKey] = nextList
            }
        }
        return PreparedPhotoRecovery(
            normalizedPendingPhotos = normalized,
            stagingToResume = stagingToResume,
            uploadsToResume = uploadsToResume,
            promotedGenerationIncrements = promotedIncrements,
        )
    }

    /** Launches replacement staging/upload workers under the new [hubScope]/[activeScope] (`P1-01(R22)`). Caller MUST hold [hubStorageLock]. */
    internal fun resumeRecoveredPhotosLocked(
        recovery: PreparedPhotoRecovery,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ) {
        val startHubGen = currentGenLocked()
        for ((sessionKey, photoId, file) in recovery.stagingToResume) {
            launchStageAndUpload(sessionKey, photoId, file, hubScope, activeScope, startHubGen)
        }
        for ((sessionKey, photoId, staged) in recovery.uploadsToResume) {
            activeScope.launch { uploadStagedPhoto(sessionKey, photoId, staged) }
        }
    }

    fun attachPhoto(
        context: Context,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) {
        photoOnlyWords = SpatialLocale.wrapContext(context.applicationContext).getString(R.string.spacepro_photo_only_text)
        val photoId = beginPhotoCapture(
            sessionKey = sessionKey,
            expectedHubGen = expectedHubGen,
            expectedDictationOwner = expectedDictationOwner,
        ) ?: return
        try {
            PhotoCaptureActivity.launch(context.applicationContext, sessionKey, photoId)
        } catch (_: RuntimeException) {
            onPhotoCaptureFailed(sessionKey, photoId, PhotoFailure.CaptureFailed)
        }
    }

    /** Adds a Capturing tile and returns its id, or null when no photo can be taken now (Demo, offline, no room). */
    fun beginPhotoCapture(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ): String? {
        return synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return null
            val current = state.value
            if (isLockedByOtherDictationOwner(current, sessionKey, expectedDictationOwner)) return null
            if (current.workspaceMode == WorkspaceMode.Demo) {
                state.update { it.copy(photoNotice = PhotoFailure.DemoMode) }
                return null
            }
            if (activeComposerProvider() == null || activeHubScopeProvider() == null) {
                state.update { it.copy(photoNotice = PhotoFailure.Offline) }
                return null
            }
            // Photos of a message still on its way keep their slot: a failed send brings them back to the composer.
            val held = current.pendingPhotos[sessionKey].orEmpty().size + current.sendingPhotos[sessionKey].orEmpty().size
            if (PhotoSizingPolicy.roomFor(held, imageLimitsFor(sessionKey)) <= 0) return null
            val photoId = "photo-${UUID.randomUUID()}"
            val _ = reducePhotos(sessionKey, PhotoEvent.CaptureStarted(photoId, "$photoId.jpg"))
            // Bump composer generation without discarding an untouched restored draft until a photo is actually captured.
            onComposerGenerationBumpedLocked(sessionKey)
            // A new attempt replaces an earlier camera notice; a failure sets it again.
            state.update { it.copy(photoNotice = null) }
            photoId
        }
    }

    /** The image limits for [sessionKey]'s agent: its own row of the hub's table, else the top level (phone: `forAgent`). */
    private fun imageLimitsFor(sessionKey: SessionKey): ImageLimits =
        activeImageLimitsProvider().forAgent(state.value.sessions.firstOrNull { it.key == sessionKey }?.agent)

    /** The camera wrote [file] for [photoId]: stage it as a JPEG and send it to the session's computer. */
    fun onPhotoCaptured(sessionKey: SessionKey, photoId: String, file: File) {
        // The camera worked (for example after a Retry that allowed it): an earlier camera notice is no longer true.
        val (accepted, attemptId) = synchronized(hubStorageLock) {
            state.update { it.copy(photoNotice = null) }
            val reduced = reducePhotos(sessionKey, PhotoEvent.Captured(photoId, file.absolutePath))
            val nextAttempt = if (reduced) {
                val id = ++nextCaptureAttemptId
                captureAttemptByPhotoId[photoId] = id
                stagingBarrierByPhotoId[photoId] = StagingAttemptBarrier(attemptId = id)
                // Keep untouched restored-draft identity until staging succeeds so a staging failure
                // followed by tile removal still allows late delivery-receipt cleanup.
                onComposerGenerationBumpedLocked(sessionKey)
                id
            } else {
                null
            }
            reduced to nextAttempt
        }
        if (!accepted) {
            // No tile waits for this photo any more, typically because Android ended Persona while the camera was
            // open. It cannot be matched to a message, so say so instead of dropping it silently.
            deleteFile(file)
            state.update { it.copy(photoNotice = PhotoFailure.CaptureFailed) }
            return
        }
        val (hubScope, activeScope, startHubGen) = synchronized(hubStorageLock) {
            Triple(activeHubScopeProvider(), activeScopeProvider() ?: defaultScope, currentGenLocked())
        }
        launchStageAndUpload(sessionKey, photoId, file, hubScope, activeScope, startHubGen, attemptId)
    }

    private fun launchStageAndUpload(
        sessionKey: SessionKey,
        photoId: String,
        file: File,
        hubScope: HubScope?,
        activeScope: CoroutineScope,
        startHubGen: Long,
        explicitAttemptId: Long? = null,
    ) {
        val limits = imageLimitsFor(sessionKey)
        val (barrier, attemptId) = synchronized(hubStorageLock) {
            val resolvedAttempt = explicitAttemptId
                ?: captureAttemptByPhotoId[photoId]
                ?: (++nextCaptureAttemptId).also { captureAttemptByPhotoId[photoId] = it }
            val resolvedBarrier = stagingBarrierByPhotoId[photoId]?.takeIf { it.attemptId == resolvedAttempt }
                ?: StagingAttemptBarrier(attemptId = resolvedAttempt).also {
                    stagingBarrierByPhotoId[photoId] = it
                }
            resolvedBarrier to resolvedAttempt
        }
        activeScope.launch {
            // P1-04(R25): Loop on the durable per-attempt barrier so cancelling any number of
            // intermediate recovery workers NEVER breaks predecessor serialization, and NEVER
            // delete `completedStagedPath` before atomically committing `PhotoEvent.Staged`!
            var staged: File? = null
            while (staged == null) {
                var waiterToAwait: CompletableDeferred<Unit>? = null
                var shouldRunStager = false
                var myDoneSignal: CompletableDeferred<Unit>? = null
                val preResolved: File? = synchronized(hubStorageLock) {
                    if (activeHubScopeProvider() !== hubScope) return@launch
                    if (captureAttemptByPhotoId[photoId] != attemptId) return@launch
                    val stillTracked = state.value.pendingPhotos[sessionKey].orEmpty().any { it.id == photoId }
                    if (!stillTracked) {
                        retireAttemptLocked(photoId, attemptId)
                        return@launch
                    }
                    val activeWait = barrier.stagerDone?.takeIf { !it.isCompleted }
                    if (activeWait != null) {
                        waiterToAwait = activeWait
                        null
                    } else {
                        val existingCompleted = barrier.completedStagedPath?.let(::File)?.takeIf(File::exists)
                        if (existingCompleted != null) {
                            existingCompleted
                        } else if (barrier.stagerClaimed || (file.path.isEmpty() || !file.exists())) {
                            // If a prior attempt already ran and left neither source nor output, fail cleanly.
                            // (Fresh capture tests using fake non-existent paths with custom `photoStager` have
                            // `stagerClaimed == false && file.path.isNotEmpty()` so they still run below!)
                            if (barrier.stagerClaimed || file.path.isEmpty()) {
                                if (reducePhotos(sessionKey, PhotoEvent.CaptureFailed(photoId, PhotoFailure.CaptureFailed))) {
                                    onComposerGenerationBumpedLocked(sessionKey)
                                }
                                retireAttemptLocked(photoId, attemptId)
                                return@launch
                            }
                            barrier.stagerClaimed = true
                            myDoneSignal = CompletableDeferred()
                            barrier.stagerDone = myDoneSignal
                            shouldRunStager = true
                            null
                        } else {
                            barrier.stagerClaimed = true
                            myDoneSignal = CompletableDeferred()
                            barrier.stagerDone = myDoneSignal
                            shouldRunStager = true
                            null
                        }
                    }
                }
                if (waiterToAwait != null) {
                    waiterToAwait.await()
                    continue
                }
                if (preResolved != null) {
                    staged = preResolved
                    break
                }
                if (shouldRunStager) {
                    val doneSignal = myDoneSignal!!
                    try {
                        val output = photoStager(file, limits)
                        synchronized(hubStorageLock) {
                            val stillTracked = state.value.pendingPhotos[sessionKey].orEmpty().any { it.id == photoId }
                            if (captureAttemptByPhotoId[photoId] == attemptId && stillTracked) {
                                barrier.completedStagedPath = output.absolutePath
                            }
                        }
                        staged = output
                    } catch (cancelled: CancellationException) {
                        val transferred = synchronized(hubStorageLock) {
                            val tx = isPhotoTransferredLocked(photoId, startHubGen)
                            if (tx && captureAttemptByPhotoId[photoId] == attemptId && barrier.completedStagedPath == null) {
                                // P2-04(R26): If `photoStager` already wrote the staged JPEG and deleted `src`
                                // before cancellation discarded the dispatcher return, recover the output file
                                // onto the durable barrier before allowing restaging!
                                val maybeStaged = stagedFileFor(file).takeIf { !file.exists() && it.exists() && it.length() > 0L }
                                val stillTracked = state.value.pendingPhotos[sessionKey].orEmpty().any { it.id == photoId }
                                if (maybeStaged != null && stillTracked) {
                                    barrier.completedStagedPath = maybeStaged.absolutePath
                                } else {
                                    barrier.stagerClaimed = false
                                }
                            }
                            tx
                        }
                        if (!transferred) {
                            deleteFile(file)
                            deleteFile(stagedFileFor(file))
                        }
                        throw cancelled
                    } catch (_: Exception) {
                        val transferred = synchronized(hubStorageLock) { isPhotoTransferredLocked(photoId, startHubGen) }
                        if (!transferred) {
                            deleteFile(file)
                        }
                        synchronized(hubStorageLock) {
                            if (activeHubScopeProvider() === hubScope &&
                                captureAttemptByPhotoId[photoId] == attemptId &&
                                reducePhotos(sessionKey, PhotoEvent.CaptureFailed(photoId, PhotoFailure.CaptureFailed))
                            ) {
                                retireAttemptLocked(photoId, attemptId)
                                onComposerGenerationBumpedLocked(sessionKey)
                            }
                        }
                        return@launch
                    } finally {
                        doneSignal.complete(Unit)
                    }
                }
            }
            val finalStaged = staged ?: return@launch
            var transferred = false
            val stagedOk = synchronized(hubStorageLock) {
                transferred = isPhotoTransferredLocked(photoId, startHubGen)
                if (transferred || activeHubScopeProvider() !== hubScope || captureAttemptByPhotoId[photoId] != attemptId) {
                    false
                } else {
                    val ok = reducePhotos(sessionKey, PhotoEvent.Staged(photoId, finalStaged.absolutePath))
                    if (ok) {
                        // P1-04(R25): Retire barrier & attempt atomically ONLY once Staged -> Uploading commits!
                        retireAttemptLocked(photoId, attemptId)
                        onComposerPhotosMutatedLocked(sessionKey)
                    }
                    ok
                }
            }
            if (!stagedOk) {
                if (!transferred) {
                    deleteFile(finalStaged)
                }
                return@launch
            }
            uploadStagedPhoto(sessionKey, photoId, finalStaged)
        }
    }

    /**
     * Uploads a staged photo into the computer's attachments, waiting a little for the connection to catch up (it often
     * lags after the camera Activity). A failure keeps the file, so the tile's Retry sends it again.
     */
    suspend fun uploadStagedPhoto(sessionKey: SessionKey, photoId: String, staged: File) {
        val (hubScope, service, startHubGen) = synchronized(hubStorageLock) {
            Triple(activeHubScopeProvider(), activeComposerProvider(), currentGenLocked())
        }
        if (service == null) {
            synchronized(hubStorageLock) {
                if (activeHubScopeProvider() === hubScope) {
                    val _ = reducePhotos(sessionKey, PhotoEvent.UploadFailed(photoId, PhotoFailure.UploadOffline, retryable = true))
                }
            }
            return
        }
        (service as? MessageTransport)?.readyToSend?.let { ready ->
            val _ = withTimeoutOrNull(UPLOAD_READY_WAIT_MILLIS) { ready.first { it } }
        }
        val event = try {
            PhotoEvent.Uploaded(photoId, service.upload(sessionKey, "$photoId.jpg", staged, "attachment"))
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: ComposerOperationException) {
            val reason = PhotoAttachmentReducer.uploadFailureFor(error.text.key)
            PhotoEvent.UploadFailed(photoId, reason, reason.retryable)
        } catch (_: Exception) {
            PhotoEvent.UploadFailed(photoId, PhotoFailure.UploadFailed, retryable = true)
        }
        val shouldDeleteStaged = synchronized(hubStorageLock) {
            if (activeHubScopeProvider() !== hubScope || isPhotoTransferredLocked(photoId, startHubGen)) {
                false
            } else {
                !reducePhotos(sessionKey, event)
            }
        }
        if (shouldDeleteStaged) deleteFile(staged)
    }

    /** The capture did not produce a photo: Cancelled drops the tile silently; anything else stays as a Failed tile. */
    fun onPhotoCaptureFailed(sessionKey: SessionKey, photoId: String, reason: PhotoFailure) {
        synchronized(hubStorageLock) {
            val changed = reducePhotos(sessionKey, PhotoEvent.CaptureFailed(photoId, reason))
            if (changed) {
                onComposerGenerationBumpedLocked(sessionKey)
            }
            if (reason in setOf(PhotoFailure.NoCamera, PhotoFailure.NoCameraApp, PhotoFailure.PermissionDenied)) {
                state.update { it.copy(photoNotice = reason) }
            }
            if (changed && state.value.pendingPhotos[sessionKey].isNullOrEmpty()) {
                onPendingPhotosRemovedLocked(sessionKey)
            }
        }
    }

    private fun isLockedByOtherDictationOwner(
        current: SpatialUiState,
        sessionKey: SessionKey,
        expectedDictationOwner: SpatialDictationOwner?,
    ): Boolean = expectedDictationOwner != null &&
        current.activeDictationSessionKey == sessionKey &&
        current.activeDictationOwner != expectedDictationOwner

    fun removePendingPhoto(
        sessionKey: SessionKey,
        photoId: String,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) {
        val photo = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (isLockedByOtherDictationOwner(state.value, sessionKey, expectedDictationOwner)) return
            val existing = state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
            transferredPhotoFromGen.remove(photoId)
            retireAttemptLocked(photoId)
            val _ = reducePhotos(sessionKey, PhotoEvent.Removed(photoId))
            val unstagedTile = existing.state is PhotoState.Capturing ||
                existing.state is PhotoState.Staging ||
                (existing.state is PhotoState.Failed && !existing.state.reason.afterCapture)
            if (unstagedTile) {
                onComposerGenerationBumpedLocked(sessionKey)
            } else {
                onComposerPhotosMutatedLocked(sessionKey)
            }
            onPendingPhotosRemovedLocked(sessionKey)
            existing
        }
        deleteLocalPhoto(photo)
    }

    /** The tile's Retry: sends a kept photo again, or opens the camera again when there is nothing to send. */
    fun retryPendingPhoto(
        context: Context,
        sessionKey: SessionKey,
        photoId: String,
        expectedHubGen: Long? = null,
        expectedDictationOwner: SpatialDictationOwner? = null,
    ) {
        val (failed, after, launchScope) = synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (isLockedByOtherDictationOwner(state.value, sessionKey, expectedDictationOwner)) return
            val before = state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
            val failedState = before.state as? PhotoState.Failed ?: return
            if (!reducePhotos(sessionKey, PhotoEvent.RetryRequested(photoId))) return
            val next = state.value.pendingPhotos[sessionKey].orEmpty().firstOrNull { it.id == photoId } ?: return
            Triple(failedState, next, activeScopeProvider() ?: defaultScope)
        }
        when (after.state) {
            PhotoState.Uploading -> {
                val staged = File(after.localPath)
                launchScope.launch { uploadStagedPhoto(sessionKey, photoId, staged) }
            }
            PhotoState.Capturing -> try {
                PhotoCaptureActivity.launch(
                    context.applicationContext,
                    sessionKey,
                    photoId,
                    openSettingsIfBlocked = failed.reason == PhotoFailure.PermissionDenied,
                )
            } catch (_: RuntimeException) {
                onPhotoCaptureFailed(sessionKey, photoId, PhotoFailure.CaptureFailed)
            }
            else -> Unit
        }
    }

    /** Applies [event] to [sessionKey]'s photos; false when the photo is no longer there (removed or sent). */
    private fun reducePhotos(sessionKey: SessionKey, event: PhotoEvent): Boolean {
        var known = false
        state.update { current ->
            val list = current.pendingPhotos[sessionKey].orEmpty()
            known = event is PhotoEvent.CaptureStarted || list.any { it.id == event.id }
            if (!known) return@update current
            current.copy(pendingPhotos = current.pendingPhotos.withPhotos(sessionKey, PhotoAttachmentReducer.reduce(list, event)))
        }
        return known
    }

    fun deleteLocalPhoto(photo: PendingPhoto) {
        if (photo.localPath.isNotBlank()) deleteFile(File(photo.localPath))
    }

    /** Where [PhotoStager.stage] writes the upload copy of [source]. */
    private fun stagedFileFor(source: File): File = File(source.parentFile, "upload-${source.nameWithoutExtension}.jpg")

    /**
     * Clears what earlier runs left in the capture [directory] (a process killed mid-send, a cancelled staging), keeping
     * the files a photo in the composer, or one being sent, still points at. Files written since [sweptBefore] stay too:
     * the camera may still be writing one for a capture that outlived the app's process.
     */
    fun sweepPhotoCaptures(
        directory: File,
        sweptBefore: Long = System.currentTimeMillis() - CAPTURE_SWEEP_GRACE_MILLIS,
    ) {
        val current = state.value
        val kept = (
            current.pendingPhotos.values.flatten() +
                current.sendingPhotos.values.flatten() +
                deferredRestorePhotosProvider()
            )
            .mapNotNull { photo -> photo.localPath.takeIf { it.isNotBlank() }?.let { File(it).absoluteFile } }
            .toSet()
        directory.listFiles()
            ?.filter { it.isFile && it.absoluteFile !in kept && it.lastModified() < sweptBefore }
            ?.forEach(::deleteFile)
    }

    private fun deleteFile(file: File) {
        if (file.exists() && !file.delete()) file.deleteOnExit()
    }

    companion object {
        /** How long a photo upload waits for the connection to catch up after the camera (the phone waits as long). */
        const val UPLOAD_READY_WAIT_MILLIS = 15_000L
        /** How old a capture file must be before the start-up sweep may delete it. */
        const val CAPTURE_SWEEP_GRACE_MILLIS = 10 * 60 * 1000L
    }
}
