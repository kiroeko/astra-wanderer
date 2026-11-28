using Astra.Network;

namespace Astra.Game;

public partial class BackendLobby
{
    private BackendClient? _liveBackend;
    private BackendChatSubscription? _liveChat;
    private CancellationTokenSource? _liveStop;
    private bool _liveReady;
    private bool _roomsDirty;
    private double _roomsPollDue;

    private void EnsureLiveSubscription()
    {
        var backend = _backend?.Session is null ? null : _backend;
        var chat = backend is not null && PollingCommunity && _community.CurrentTab == ChatTab && SelectedChat() is { } selected
            ? new BackendChatSubscription(selected.Scope, selected.Key, selected.Character) : null;
        if (ReferenceEquals(backend, _liveBackend) && chat == _liveChat)
            return;

        StopLiveSubscription();
        if (backend is null)
            return;
        _liveBackend = backend;
        _liveChat = chat;
        _liveStop = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token);
        _ = ObserveLiveAsync(backend, chat, _liveStop.Token);
    }

    private void StopLiveSubscription()
    {
        _liveStop?.Cancel();
        _liveStop?.Dispose();
        _liveStop = null;
        _liveBackend = null;
        _liveChat = null;
        _liveReady = false;
    }

    private async Task ObserveLiveAsync(BackendClient backend, BackendChatSubscription? chat, CancellationToken stop)
    {
        while (!stop.IsCancellationRequested)
        {
            try
            {
                await foreach (var change in backend.LiveAsync(chat, stop))
                {
                    if (stop.IsCancellationRequested)
                        return;
                    if (change == BackendChange.Ready)
                        _liveReady = true;
                    if (change is BackendChange.Ready or BackendChange.Rooms)
                        _roomsDirty = true;
                    if (change is BackendChange.Ready or BackendChange.Matchmaking or BackendChange.Notifications)
                        _partyPollDue = 0;
                    if (change is BackendChange.Ready or BackendChange.Chat or BackendChange.Notifications)
                        _communityPollDue = 0;
                }
            }
            catch (Exception error) when (IsBackendError(error) || error is IOException or ObjectDisposedException) { }
            finally
            {
                if (!stop.IsCancellationRequested)
                    _liveReady = false;
            }
            if (stop.IsCancellationRequested)
                return;
            try { await Task.Delay(TimeSpan.FromSeconds(2), stop); }
            catch (OperationCanceledException) { return; }
        }
    }

    private async Task RefreshLiveRoomsAsync(CancellationToken stop)
    {
        _roomsPollDue = 1;
        _roomsDirty = false;
        var backend = _backend!;
        var rooms = await backend.RoomsAsync(stop);
        if (ReferenceEquals(backend, _backend) && Visible && _worlds.Visible && !_busy && !stop.IsCancellationRequested)
            SetRooms(rooms, SelectedRoom()?.Id);
        else
            _roomsDirty = true;
    }
}
