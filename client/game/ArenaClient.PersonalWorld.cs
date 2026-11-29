using System.Net;
using Astra.Network;
using Astra.Network.Wire;

namespace Astra.Game;

public partial class ArenaClient
{
    private BackendGrant? _personalWorldReached;
    private BackendGrant? _personalWorldRecoveryAttempted;
    private BackendGrant? _personalWorldRecoveryBlocked;
    private BackendGrant? _personalWorldArrival;
    private CancellationTokenSource? _personalWorldRecovery;

    private static bool MayRecoverAfterLoss(GameClient client) => client.ServerFailure switch
    {
        FailureCode.ResumeExpired or FailureCode.RoomNotFound or FailureCode.RoomFailed or FailureCode.RoomAuthorityLost => true,
        null => client.RoomTimedOut || client.ReconnectAttempts > 0 || client.TransportReason is 4001 or 5003,
        _ => false,
    };

    private bool TryRecoverPersonalWorld(bool automatic = false)
    {
        var grant = _personalWorldReached;
        var current = _managedGrant;
        if (_exiting || _leaving || _personalWorldRecovery is not null || grant is null ||
            current?.Room.WorldId != grant.Room.WorldId || ReferenceEquals(grant, _personalWorldRecoveryBlocked) ||
            automatic && ReferenceEquals(grant, _personalWorldRecoveryAttempted))
            return false;

        _personalWorldRecoveryAttempted = grant;
        var recovery = new CancellationTokenSource();
        _personalWorldRecovery = recovery;
        RecoverPersonalWorld(grant, current!, recovery);
        return true;
    }

    private async void RecoverPersonalWorld(BackendGrant previous, BackendGrant current, CancellationTokenSource recovery)
    {
        var message = _client?.ServerFailure == FailureCode.RoomFailed
            ? "房间运行异常，正在重新进入原世界…"
            : "正在重新进入原世界…";
        _hud.ShowConnection(message, true, false, reconnecting: true);
        try
        {
            var replacement = await _lobby.RecoverPersonalWorldAsync(previous, recovery.Token);
            if (_exiting || _leaving || recovery.IsCancellationRequested || !ReferenceEquals(_managedGrant, current))
                return;
            if (await JoinManagedAsync(replacement, _managedCharacterName, recovery.Token))
            {
                _personalWorldArrival = replacement;
                _lobby.RetireRoomCommunity(current);
            }
            else if (!_exiting && !_leaving && !recovery.IsCancellationRequested)
                _hud.ShowConnection("未能连接新的房间宿主。可以重试进入原世界。", false, true);
        }
        catch (OperationCanceledException) when (recovery.IsCancellationRequested) { }
        catch (Exception error) when (BackendLobby.IsBackendError(error) || error is IOException or FormatException or TimeoutException)
        {
            if (_exiting || _leaving || recovery.IsCancellationRequested)
                return;
            var retryable = error is TimeoutException or HttpRequestException;
            if (!retryable)
                _personalWorldRecoveryBlocked = previous;
            var failure = error switch
            {
                TimeoutException or HttpRequestException => "暂时无法重新进入原世界。可以重试，或返回大厅。",
                BackendException { Status: HttpStatusCode.NotFound or HttpStatusCode.Forbidden } =>
                    "这次联机已无法恢复。请返回大厅。",
                _ => BackendLobby.Describe(error),
            };
            _hud.ShowConnection(failure, false, retryable);
        }
        finally
        {
            _personalWorldRecovery = null;
            recovery.Dispose();
        }
    }
}
