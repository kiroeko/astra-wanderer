using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private Control _partyPanel = null!;
    private LineEdit _accountId = null!;
    private LineEdit _inviteAccount = null!;
    private LineEdit _matchRoom = null!;
    private LineEdit _matchRegion = null!;
    private SpinBox _matchMinimum = null!;
    private SpinBox _matchLevelGap = null!;
    private Label _partyStatus = null!;
    private OptionButton _inviteList = null!;
    private Button _readyParty = null!;
    private BackendParty? _party;
    private BackendPartyInvite[] _invites = [];
    private bool _showParty;
    private bool _polling;
    private double _heartbeatDue;
    private double _partyPollDue;
    private string? _lastMatchedTicket;

    private void InitializeParties()
    {
        _partyPanel = GetNode<Control>("%PartyPanel");
        _accountId = GetNode<LineEdit>("%AccountID");
        _inviteAccount = GetNode<LineEdit>("%InviteAccount");
        _matchRoom = GetNode<LineEdit>("%MatchRoomID");
        var filters = AddRow((Container)_partyPanel);
        _partyPanel.MoveChild(filters, _matchRoom.GetIndex() + 1);
        _matchRegion = AddField(filters, "MatchRegion", "区服（可选）", 24);
        _matchMinimum = AddQuantity(filters, "MatchMinimum", "最少人数", 0, 8);
        _matchMinimum.TooltipText = "0 表示等待满员。指定最少人数后，排队满 8 秒可提前开局。";
        _matchLevelGap = AddQuantity(filters, "MatchLevelGap", "最大等级差", 0, 10_000);
        _matchLevelGap.TooltipText = "0 表示不限制等级差。";
        _partyStatus = GetNode<Label>("%PartyStatus");
        _inviteList = GetNode<OptionButton>("%InviteList");
        _readyParty = GetNode<Button>("%ReadyParty");
        var menu = GetNode<Button>("%PartyMenu");
        var create = GetNode<Button>("%CreateParty");
        var invite = GetNode<Button>("%InvitePlayer");
        var accept = GetNode<Button>("%AcceptInvite");
        var decline = GetNode<Button>("%DeclineInvite");
        var leave = GetNode<Button>("%LeaveParty");
        var queue = GetNode<Button>("%QueueMatch");
        var cancel = GetNode<Button>("%CancelMatch");
        var back = GetNode<Button>("%ReturnToRooms");
        _buttons = [.. _buttons, menu, create, invite, accept, decline, _readyParty, leave, queue, cancel, back];
        menu.Pressed += () => Run(async stop =>
        {
            _showParty = true;
            _accountId.Text = _backend!.Session!.Id;
            UpdatePanels();
            await RefreshPartyAsync(stop);
        });
        create.Pressed += () => Run(async stop =>
        {
            await _backend!.CreatePartyAsync(2, stop);
            await RefreshPartyAsync(stop);
        });
        invite.Pressed += () => Run(async stop =>
        {
            if (!HasParty(out var party))
                return;
            await _backend!.InviteAsync(party.Id, _inviteAccount.Text.Trim(), stop);
            _inviteAccount.Clear();
            _message.Text = "已发送邀请。";
        });
        accept.Pressed += () => Run(stop => ReplyInviteAsync(true, stop));
        decline.Pressed += () => Run(stop => ReplyInviteAsync(false, stop));
        _readyParty.Pressed += () => Run(ReadyPartyAsync);
        leave.Pressed += () => Run(async stop =>
        {
            if (!HasParty(out var party))
                return;
            await _backend!.LeavePartyAsync(party.Id, stop);
            await RefreshPartyAsync(stop);
        });
        queue.Pressed += () => Run(QueueMatchAsync);
        cancel.Pressed += () => Run(async stop =>
        {
            await _backend!.CancelMatchAsync(stop);
            _message.Text = "已取消匹配。";
        });
        back.Pressed += () =>
        {
            _showParty = false;
            UpdatePanels();
        };
    }

    public override void _Process(double delta)
    {
        _heartbeatDue -= delta;
        _partyPollDue -= delta;
        _communityPollDue -= delta;
        _roomsPollDue -= delta;
        EnsureLiveSubscription();
        EnsureRoomLobbySubscription();
        if (_backend?.Session is null || _polling || _busy)
            return;
        ApplyPendingRoomLobby();
        var heartbeat = _heartbeatDue <= 0;
        var pollParty = Visible && _showParty && _partyPollDue <= 0;
        var pollCommunity = PollingCommunity && _communityPollDue <= 0;
        var pollRooms = !_roomLobbyReady && _roomsPollDue <= 0 && RoomLobbyVisible;
        if (heartbeat || pollParty || pollCommunity || pollRooms)
            PollAsync(heartbeat, pollParty, pollCommunity, pollRooms);
    }

    private async void PollAsync(bool heartbeat, bool pollParty, bool pollCommunity, bool pollRooms)
    {
        _polling = true;
        try
        {
            if (heartbeat)
            {
                _heartbeatDue = 15;
                await _backend!.HeartbeatAsync(_lifetime.Token);
            }
            if (pollParty && !_busy && Visible && _showParty)
            {
                _partyPollDue = _liveReady ? 6 : 1.5;
                await RefreshPartyAsync(_lifetime.Token);
            }
            if (pollCommunity && !_busy && PollingCommunity)
            {
                _communityPollDue = _liveReady ? 8 : _community.CurrentTab == ChatTab ? 2 : 4;
                await PollCommunityAsync(_lifetime.Token);
            }
            if (pollRooms && !_roomLobbyReady && !_busy && RoomLobbyVisible)
                await RefreshRoomsFallbackAsync(_lifetime.Token);
        }
        catch (Exception error) when (IsBackendError(error))
        {
            _partyPollDue = 5;
            _communityPollDue = 5;
            if (!_lifetime.IsCancellationRequested && Visible && !_busy)
            {
                _message.Text = Describe(error);
                UpdatePanels();
            }
        }
        finally { _polling = false; }
    }

    private async Task RefreshPartyAsync(CancellationToken stop)
    {
        var backend = _backend!;
        var party = await backend.PartyAsync(stop);
        var invites = await backend.PartyInvitesAsync(stop);
        var match = await backend.CurrentMatchAsync(stop);
        stop.ThrowIfCancellationRequested();
        if (!ReferenceEquals(backend, _backend) || backend.Session is null)
            return;

        var selected = SelectedInvite()?.Id;
        _party = party;
        _invites = invites;
        SetOptions(_inviteList, invites.Select(item => $"{item.FromName} 邀请你组队"),
            Array.FindIndex(invites, item => item.Id == selected), "暂无邀请");
        _partyStatus.Text = party is null ? "当前可以单人匹配。" : string.Join("\n", party.Members.Select(member =>
            $"{member.DisplayName}{(party.LeaderId == member.AccountId ? "（队长）" : "")} · " +
            $"{(member.Online ? "在线" : "离线")} · {(member.Ready ? "已准备" : "未准备")}"));
        _readyParty.Text = SelfReady() ? "取消准备" : "设为准备";
        PresentMatch(match);
    }

    private bool HasParty(out BackendParty party)
    {
        if (_party is not null)
        {
            party = _party;
            return true;
        }
        _message.Text = "先创建或加入队伍。";
        party = null!;
        return false;
    }

    private BackendPartyInvite? SelectedInvite() => _inviteList.Selected >= 0 && _inviteList.Selected < _invites.Length
        ? _invites[_inviteList.Selected] : null;

    private async Task ReplyInviteAsync(bool accept, CancellationToken stop)
    {
        var invite = SelectedInvite();
        if (invite is null)
            return;
        if (accept)
            await _backend!.AcceptInviteAsync(invite, stop);
        else
            await _backend!.DeclineInviteAsync(invite, stop);
        await RefreshPartyAsync(stop);
    }

    private bool SelfReady() => _party?.Members.Any(member => member.AccountId == _backend?.Session?.Id && member.Ready) == true;

    private async Task ReadyPartyAsync(CancellationToken stop)
    {
        if (!HasParty(out var party))
            return;
        if (SelectedCharacter() is not { } character)
        {
            _message.Text = "先在房间列表选择角色。";
            return;
        }
        await _backend!.ReadyAsync(party.Id, character.Id, !SelfReady(), stop);
        await RefreshPartyAsync(stop);
    }

    private async Task QueueMatchAsync(CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character)
        {
            _message.Text = "先在房间列表选择角色。";
            return;
        }
        if (_party is { } party && party.LeaderId != _backend!.Session!.Id)
        {
            _message.Text = "由队长发起匹配。";
            return;
        }
        var roomId = _matchRoom.Text.Trim();
        var mode = roomId.Length == 0 ? SelectedMode : (await _backend!.RoomAsync(roomId, stop)).Mode;
        var options = roomId.Length == 0
            ? new BackendMatchOptions(_matchRegion.Text.Trim(), (int)_matchMinimum.Value, (int)_matchLevelGap.Value)
            : null;
        var status = await _backend!.MatchAsync(mode, _party?.Id ?? "", _party is null ? character.Id : "", roomId, stop, options);
        stop.ThrowIfCancellationRequested();
        PresentMatch(status);
    }

    private void PresentMatch(BackendMatch match)
    {
        if (match.Grant is { } grant && _lastMatchedTicket != grant.Ticket && Visible)
        {
            _lastMatchedTicket = grant.Ticket;
            var name = _characterList.FirstOrDefault(item => item.Id == grant.CharacterId)?.Name ?? "玩家";
            Hide();
            RoomRequested?.Invoke(grant, name);
        }
        else if (match.State == "queued")
        {
            _message.Text = "正在等待匹配…";
        }
        else if (match.State == "failed")
        {
            _message.Text = "有角色已在其他房间。取消后可重新发起匹配。";
        }
        else if (_message.Text == "正在等待匹配…")
        {
            _message.Text = "匹配已结束。";
        }
    }
}
