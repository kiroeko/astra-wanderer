using Astra.Network;

namespace Astra.Game;

public partial class BackendLobby
{
    private BackendClient? _liveBackend;
    private BackendChatSubscription? _liveChat;
    private CancellationTokenSource? _liveStop;
    private bool _liveReady;
    private BackendClient? _roomLobbyBackend;
    private CancellationTokenSource? _roomLobbyStop;
    private BackendRoomLobbyView? _pendingRoomLobby;
    private bool _roomLobbyReady;
    private double _roomsPollDue;

    private bool RoomLobbyVisible => Visible && _worlds.Visible;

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
                await foreach (var change in backend.LiveAsync(chat, stop, roomChanges: false))
                {
                    if (stop.IsCancellationRequested)
                        return;
                    if (change == BackendChange.Ready)
                        _liveReady = true;
                    if (change is BackendChange.Ready or BackendChange.Matchmaking or BackendChange.Notifications)
                        _partyPollDue = 0;
                    if (change is BackendChange.Ready or BackendChange.Chat or BackendChange.Notifications)
                        _communityPollDue = 0;
                }
            }
            catch (Exception error) when (IsBackendError(error) || error is InvalidDataException or IOException or ObjectDisposedException) { }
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

    private void EnsureRoomLobbySubscription()
    {
        var backend = RoomLobbyVisible && _backend?.Session is not null ? _backend : null;
        if (ReferenceEquals(backend, _roomLobbyBackend))
            return;

        StopRoomLobbySubscription();
        if (backend is null)
            return;
        _roomLobbyBackend = backend;
        _roomsPollDue = 2;
        _roomLobbyStop = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token);
        _ = ObserveRoomLobbyAsync(backend, _roomLobbyStop.Token);
    }

    private void StopRoomLobbySubscription()
    {
        _roomLobbyStop?.Cancel();
        _roomLobbyStop?.Dispose();
        _roomLobbyStop = null;
        _roomLobbyBackend = null;
        _pendingRoomLobby = null;
        _roomLobbyReady = false;
    }

    private async Task ObserveRoomLobbyAsync(BackendClient backend, CancellationToken stop)
    {
        while (!stop.IsCancellationRequested)
        {
            try
            {
                await foreach (var view in backend.WatchPublicRoomsAsync(stop: stop))
                {
                    if (stop.IsCancellationRequested)
                        return;
                    _roomLobbyReady = true;
                    _pendingRoomLobby = view;
                }
            }
            catch (Exception error) when (IsBackendError(error) || error is InvalidDataException or IOException or ObjectDisposedException) { }
            finally
            {
                if (!stop.IsCancellationRequested)
                    _roomLobbyReady = false;
            }
            try { await Task.Delay(TimeSpan.FromSeconds(2), stop); }
            catch (OperationCanceledException) { return; }
        }
    }

    private void ApplyPendingRoomLobby()
    {
        if (_pendingRoomLobby is not { } view || !RoomLobbyVisible || _rooms.GetPopup().Visible)
            return;
        _pendingRoomLobby = null;
        SetRooms(view.Rooms, SelectedRoom()?.Id);
    }

    private async Task RefreshRoomsFallbackAsync(CancellationToken stop)
    {
        _roomsPollDue = 5;
        var backend = _backend!;
        var rooms = await backend.SearchPublicRoomsAsync(stop: stop);
        if (ReferenceEquals(backend, _backend) && RoomLobbyVisible && !_busy && !stop.IsCancellationRequested &&
            !_roomLobbyReady && !_rooms.GetPopup().Visible)
        {
            _pendingRoomLobby = null;
            SetRooms(rooms, SelectedRoom()?.Id);
        }
    }
}
