using System.Net;
using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private OptionButton _activityPicker = null!;
    private Button _activitySolo = null!;
    private Button _activityMultiplayer = null!;
    private Button _confirmActivityMatch = null!;
    private Button _cancelActivityMatch = null!;
    private BackendActivity[] _activities = [];
    private BackendMatch? _activityMatch;
    private string? _lastMatchedTicket;

    internal bool IsDungeon(BackendGrant grant) =>
        _activities.Any(activity => activity.Key == grant.Room.Mode && activity.Dungeon is not null);

    internal Task<BackendGrant> ExitDungeonAsync(BackendGrant grant) =>
        _backend!.ExitActivityAsync(grant, _lifetime.Token);

    private BackendActivity? SelectedActivity => Picked(_activityPicker, _activities);
    private bool MatchingActivity => _activityMatch?.State is "queued" or "preparing" or "confirming" or "allocating";

    private void InitializeActivities()
    {
        _activityPicker = GetNode<OptionButton>("%Activities");
        _activitySolo = GetNode<Button>("%ActivitySolo");
        _activityMultiplayer = GetNode<Button>("%ActivityMultiplayer");
        _confirmActivityMatch = GetNode<Button>("%ConfirmActivityMatch");
        _cancelActivityMatch = GetNode<Button>("%CancelActivityMatch");
        InitializeDungeonLineup();
        _buttons = [.. _buttons, _activitySolo, _activityMultiplayer, _confirmActivityMatch, _cancelActivityMatch];
        _activityPicker.ItemSelected += _ => UpdateActivityActions();
        _activitySolo.Pressed += () => Run(stop => StartSelectedActivityAsync(false, stop));
        _activityMultiplayer.Pressed += () => Run(stop => StartSelectedActivityAsync(true, stop));
        _confirmActivityMatch.Pressed += () => Run(ConfirmActivityMatchAsync);
        _cancelActivityMatch.Pressed += () => Run(async stop =>
        {
            await _backend!.CancelMatchAsync(stop);
            ResetActivityMatch();
            _message.Text = "已取消匹配。";
        });
    }

    private void SetActivities(BackendActivity[] activities)
    {
        var key = SelectedActivity?.Key;
        _activities = activities;
        SetOptions(_activityPicker, activities.Select(activity => activity.Name),
            Array.FindIndex(activities, activity => activity.Key == key), "暂无活动");
        UpdateActivityActions();
    }

    private void UpdateActivityActions()
    {
        var activity = SelectedActivity;
        var confirming = _activityMatch is { State: "confirming", Confirmation: { } };
        var confirmed = _activityMatch?.Confirmation?.Confirmed == true;
        var selectedMode = MatchingActivity ? _activities.FirstOrDefault(item => item.Key == _activityMatch?.Mode) : activity;
        var validLineup = UpdateDungeonLineup(selectedMode, !confirmed, !MatchingActivity || confirming);
        _activitySolo.Visible = !MatchingActivity && activity?.Solo == true;
        _activityMultiplayer.Visible = !MatchingActivity && activity?.Multiplayer == true;
        _activitySolo.Disabled = _busy || !validLineup;
        if (activity?.Multiplayer == true)
            _activityMultiplayer.Text = $"匹配联机（至少 {activity.Players} 人）";
        _cancelActivityMatch.Visible = MatchingActivity;
        var canWithdraw = _activities.Any(item => item.Key == _activityMatch?.Mode && item.Dungeon is not null);
        _confirmActivityMatch.Visible = _activityMatch is { State: "confirming", Confirmation: { } ready } &&
            (!ready.Confirmed || canWithdraw);
        _confirmActivityMatch.Text = confirmed ? "取消准备" : "准备";
        _confirmActivityMatch.Disabled = _busy || !confirmed && !validLineup;
    }

    private Task StartSelectedActivityAsync(bool multiplayer, CancellationToken stop) =>
        SelectedActivity is { } activity ? EnterActivityAsync(activity.Key, multiplayer, null, stop) : Task.CompletedTask;

    private async Task EnterActivityAsync(string key, bool multiplayer, string? party, CancellationToken stop)
    {
        var lineup = !multiplayer && SelectedActivity?.Dungeon is not null ? SelectedDungeonLineup() : null;
        var entry = await _backend!.EnterActivityAsync(key, multiplayer, party, stop, lineup);
        stop.ThrowIfCancellationRequested();
        if (entry.Grant is { } grant)
            EnterActivity(grant);
        else if (entry.Match is { } match)
            PresentMatch(match);
    }

    private async Task ConfirmActivityMatchAsync(CancellationToken stop)
    {
        if (_activityMatch is not { Id: { } ticket, Confirmation: { } confirmation })
            return;
        var lineup = !confirmation.Confirmed && _activities.Any(item => item.Key == _activityMatch.Mode && item.Dungeon is not null)
            ? SelectedDungeonLineup() : null;
        PresentMatch(await _backend!.DecideMatchConfirmationAsync(ticket, confirmation.Id, !confirmation.Confirmed, stop, lineup));
    }

    private static async Task<BackendMatch?> CurrentActivityMatchAsync(BackendClient backend, CancellationToken stop)
    {
        try
        {
            return await backend.CurrentMatchAsync(stop);
        }
        catch (BackendException error) when (error.Status == HttpStatusCode.Forbidden)
        {
            // A previous login may still hold an admission grant until its seat is released.
            return null;
        }
    }

    private void PresentMatch(BackendMatch? match)
    {
        var wasWaiting = MatchingActivity;
        _activityMatch = match;
        UpdateActivityActions();
        if (match?.Grant is { } grant && _lastMatchedTicket != grant.Ticket && Visible && _roomCommunity is null)
        {
            _lastMatchedTicket = grant.Ticket;
            EnterActivity(grant);
        }
        else if (match?.State == "confirming")
            _message.Text = match.Confirmation?.Confirmed == true ? "等待其他玩家确认…" : "已找到队友，请确认参加。";
        else if (MatchingActivity)
            _message.Text = "正在匹配队友…";
        else if (match?.State == "failed")
            _message.Text = "这次匹配未能开始，可以重新匹配。";
        else if (wasWaiting)
            _message.Text = "匹配已结束。";
    }

    private void EnterActivity(BackendGrant grant)
    {
        _lineupActivity = null;
        var name = _characterList.FirstOrDefault(character => character.Id == grant.CharacterId)?.Name ?? "玩家";
        Hide();
        RoomRequested?.Invoke(grant, name);
    }

    private void ResetActivityMatch()
    {
        _activityMatch = null;
        _lastMatchedTicket = null;
        _lineupActivity = null;
        UpdateActivityActions();
    }
}
