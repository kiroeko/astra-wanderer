using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private PoseCorrectionCache? _poseReports;
    private CancellationTokenSource? _poseUpload;
    private bool _poseUploadsPaused;

    internal void CachePoseCorrection(BackendGrant grant, ulong epoch, uint actor, PoseCorrection correction) =>
        _poseReports?.Record(grant, epoch, actor, correction);

    internal void PausePoseReportUploads()
    {
        _poseUploadsPaused = true;
        CancelPoseReportUpload();
    }

    internal void ResumePoseReportUploads()
    {
        _poseUploadsPaused = false;
        UploadPoseReports();
    }

    private void CancelPoseReportUpload()
    {
        _poseUpload?.Cancel();
        _poseUpload = null;
    }

    private void BindPoseReports(BackendClient backend) =>
        _poseReports = new PoseCorrectionCache(ProjectSettings.GlobalizePath("user://analytics/pose"),
            backend.Origin, backend.Session!.Id);

    private async void UploadPoseReports()
    {
        if (_poseUploadsPaused || _poseUpload is not null || _poseReports is not { } reports ||
            _backend is not { Session: not null } backend || _lifetime.IsCancellationRequested)
            return;
        var upload = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token);
        _poseUpload = upload;
        try
        {
            await reports.UploadAsync(backend, upload.Token);
        }
        catch (Exception error) when (IsBackendError(error) || error is OperationCanceledException or
            ObjectDisposedException or IOException or UnauthorizedAccessException) { }
        finally
        {
            if (ReferenceEquals(_poseUpload, upload))
                _poseUpload = null;
            upload.Dispose();
        }
    }
}
