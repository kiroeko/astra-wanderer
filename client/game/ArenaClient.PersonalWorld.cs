using System.Net;
using Astra.Network;
using Astra.Network.Wire;

namespace Astra.Game;

public partial class ArenaClient
{
    private BackendGrant? _personalWorldReached;
    private BackendGrant? _personalWorldRecoveryAttempted;
    private BackendGrant? _personalWorldRecoveryBlocked;
    private (BackendGrant Grant, string Notice)? _personalWorldArrival;
    private CancellationTokenSource? _personalWorldRecovery;

    private static bool MayRecoverAfterLoss(GameClient client) => client.ServerFailure switch
    {
        FailureCode.ResumeExpired or FailureCode.RoomNotFound or FailureCode.RoomFailed or FailureCode.RoomAuthorityLost => true,
        null => client.RoomTimedOut || client.ReconnectAttempts > 0 || client.TransportReason is 4001 or 5003,
        _ => false,
    };

    private bool TryRecoverPersonalWorld(bool automatic = false, bool ownerOffline = false)
    {
        var current = _managedGrant;
        var grant = ownerOffline ? current : _personalWorldReached;
        if (_exiting || _leaving || _personalWorldRecovery is not null || grant is null ||
            current?.Room.WorldId != grant.Room.WorldId || ReferenceEquals(grant, _personalWorldRecoveryBlocked) ||
            automatic && ReferenceEquals(grant, _personalWorldRecoveryAttempted))
            return false;

        _personalWorldRecoveryAttempted = grant;
        var recovery = new CancellationTokenSource();
        _personalWorldRecovery = recovery;
        RecoverPersonalWorld(grant, current!, recovery, ownerOffline);
        return true;
    }

    private async void RecoverPersonalWorld(BackendGrant previous, BackendGrant current, CancellationTokenSource recovery, bool ownerOffline)
    {
        const string returning = "世界主人已下线，正在返回自己的世界…";
        var message = ownerOffline ? returning : _client?.ServerFailure == FailureCode.RoomFailed
            ? "房间运行异常，正在重新进入原世界…"
            : "正在重新进入原世界…";
        _hud.ShowConnection(message, true, false, reconnecting: true);
        try
        {
            BackendGrant? replacement = null;
            if (!ownerOffline)
            {
                try
                {
                    replacement = await _lobby.RecoverPersonalWorldAsync(previous, recovery.Token);
                }
                catch (BackendException error) when (error.Code == "world_owner_offline")
                {
                    ownerOffline = true;
                    _hud.ShowConnection(returning, true, false, reconnecting: true);
                }
            }
            if (ownerOffline)
                replacement = await ReturnToOwnWorldAsync(recovery.Token);
            if (replacement is null || _exiting || _leaving || recovery.IsCancellationRequested || !ReferenceEquals(_managedGrant, current))
                return;
            if (await JoinManagedAsync(replacement, _managedCharacterName, recovery.Token))
            {
                _personalWorldArrival = (replacement, ownerOffline ? "世界主人已下线，已回到自己的世界。" : "已返回原世界。进行中的战斗已重开。");
                _lobby.RetireRoomCommunity(current);
            }
            else if (!_exiting && !_leaving && !recovery.IsCancellationRequested)
                _hud.ShowConnection(ownerOffline ? "世界主人已下线。可以从大厅继续自己的世界。" :
                    "未能连接新的房间宿主。可以重试进入原世界。", false, !ownerOffline);
        }
        catch (OperationCanceledException) when (recovery.IsCancellationRequested) { }
        catch (Exception error) when (BackendLobby.IsBackendError(error) || error is IOException or FormatException or TimeoutException)
        {
            if (_exiting || _leaving || recovery.IsCancellationRequested)
                return;
            var retryable = !ownerOffline && error is (TimeoutException or HttpRequestException);
            if (!retryable)
                _personalWorldRecoveryBlocked = previous;
            var failure = ownerOffline ? "世界主人已下线。可以从大厅继续自己的世界。" : error switch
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

    private async Task<BackendGrant> ReturnToOwnWorldAsync(CancellationToken stop)
    {
        using var deadline = CancellationTokenSource.CreateLinkedTokenSource(stop);
        deadline.CancelAfter(TimeSpan.FromSeconds(8));
        while (true)
        {
            try
            {
                return await _lobby.ContinueSavedWorldAsync(deadline.Token);
            }
            catch (BackendException error) when (error.Code is "conflict" or "busy" or "world_recovering" ||
                (int)error.Status is 429 or 502 or 503 or 504)
            {
            }
            catch (HttpRequestException) { }
            catch (OperationCanceledException) when (!deadline.IsCancellationRequested) { }
            await Task.Delay(TimeSpan.FromMilliseconds(250), deadline.Token);
        }
    }
}
