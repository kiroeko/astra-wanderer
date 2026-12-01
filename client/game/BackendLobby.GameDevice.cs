using Astra.Network;
using Godot;
using System.Net;

namespace Astra.Game;

public partial class BackendLobby
{
    internal event Action<string>? GameSessionEnded;

    private ConfirmationDialog _deviceDialog = null!;
    private (string User, string Session)? _deviceConfirmation;

    private void InitializeGameDeviceLogin()
    {
        _deviceDialog = new ConfirmationDialog
        {
            Name = "GameDeviceConfirmation",
            Title = "接管游戏",
            DialogText = "这个账号正在另一台设备上登录。接管后，那台设备会退出。\n如原席位仍有效，你会接着当前的游戏。",
            MinSize = new Vector2I(420, 0),
            Exclusive = true,
        };
        AddChild(_deviceDialog);
        _deviceDialog.GetOkButton().Text = "确认接管";
        _deviceDialog.GetCancelButton().Text = "取消";
        _deviceDialog.Confirmed += () => Run(ConfirmGameDeviceAsync);
        _deviceDialog.Canceled += () =>
        {
            _deviceConfirmation = null;
            _password.Clear();
            _message.Text = "已取消接管。";
        };
    }

    private async Task ConfirmGameDeviceAsync(CancellationToken stop)
    {
        if (_deviceConfirmation is not { } pending || _backend is not { } backend)
            return;
        _deviceConfirmation = null;
        _deviceDialog.Hide();
        try
        {
            await CompleteDeviceLoginAsync(backend, pending.User, _password.Text, pending.Session, stop);
        }
        finally
        {
            if (!stop.IsCancellationRequested && _deviceConfirmation is null)
                _password.Clear();
        }
    }

    private async Task CompleteDeviceLoginAsync(BackendClient backend, string user, string password, string? replace,
        CancellationToken stop)
    {
        var result = await backend.LoginGameDeviceAsync(user, password, replace, stop);
        stop.ThrowIfCancellationRequested();
        if (result.ConfirmSession is { } confirmation)
        {
            _deviceConfirmation = (user, confirmation);
            _deviceDialog.PopupCentered();
            return;
        }
        GetNode<Button>("%RegisterMode").ButtonPressed = false;
        BindPoseReports(backend);
        await backend.HeartbeatAsync(stop);
        await RefreshAsync(stop);
        if (result.Handoff is { } handoff)
        {
            _message.Text = "正在接回原席位…";
            var grant = await LocateGameHandoffAsync(backend, handoff, stop);
            if (grant is not null && _characterList.FirstOrDefault(character => character.Id == grant.CharacterId) is { } character)
            {
                EnterPersonalWorld(grant, character, stop);
                return;
            }
            _message.Text = "原席位已结束，正在从存档继续。";
        }
        if (replace is not null ||
            _playerSave is { } save && (save.RequiredQuest is not null || save.MainQuest is not null || save.Health is 0))
        {
            var entry = await backend.ContinuePlayerAsync(stop);
            if (_characterList.FirstOrDefault(character => character.Id == entry.Grant.CharacterId) is { } character)
                EnterPersonalWorld(entry.Grant, character, stop);
        }
        else
            PresentMatch(await CurrentActivityMatchAsync(backend, stop));
        UploadPoseReports();
    }

    private static async Task<BackendGrant?> LocateGameHandoffAsync(BackendClient backend, BackendRoomHandoff handoff, CancellationToken stop)
    {
        using var deadline = CancellationTokenSource.CreateLinkedTokenSource(stop);
        deadline.CancelAfter(TimeSpan.FromSeconds(30));
        try
        {
            while (true)
            {
                try { return await backend.RoomHandoffAsync(handoff, deadline.Token); }
                catch (BackendException error) when (error.Status is HttpStatusCode.NotFound or HttpStatusCode.Gone) { return null; }
                catch (BackendException error) when (error.Code == "seat_recovering" ||
                    error.Status is HttpStatusCode.BadGateway or HttpStatusCode.ServiceUnavailable or HttpStatusCode.GatewayTimeout) { }
                catch (HttpRequestException) { }
                await Task.Delay(300, deadline.Token);
            }
        }
        catch (OperationCanceledException) when (!stop.IsCancellationRequested) { return null; }
    }

    internal void EndGameSession(string notice)
    {
        if (_backend is not { } backend)
            return;
        CancelPoseReportUpload();
        StopLiveSubscription();
        _backend = null;
        backend.Dispose();
        _showRecovery = false;
        _password.Clear();
        ResetSignedInState();
        GameSessionEnded?.Invoke(notice);
        Open(message: notice);
    }
}
