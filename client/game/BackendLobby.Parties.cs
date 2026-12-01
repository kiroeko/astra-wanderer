using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private Control _partyPanel = null!;
    private LineEdit _accountId = null!;
    private LineEdit _inviteAccount = null!;
    private OptionButton _inviteFriend = null!;
    private OptionButton _partyMode = null!;
    private SpinBox _partyCapacity = null!;
    private Label _partyStatus = null!;
    private OptionButton _inviteList = null!;
    private Button _readyParty = null!;
    private Button _createParty = null!;
    private Button _sharePartyWorld = null!;
    private Button _visitPartyWorld = null!;
    private Button _queuePartyMatch = null!;
    private BackendParty? _party;
    private BackendPartyInvite[] _invites = [];
    private BackendPublicAccount[] _partyFriends = [];
    private bool _showParty;
    private bool _polling;
    private bool _matchChanged;
    private double _heartbeatDue;
    private double _partyPollDue;

    private void InitializeParties()
    {
        _partyPanel = GetNode<Control>("%PartyPanel");
        _accountId = GetNode<LineEdit>("%AccountID");
        _inviteAccount = GetNode<LineEdit>("%InviteAccount");
        var inviteActions = (Container)_inviteAccount.GetParent();
        _inviteFriend = AddPicker(inviteActions, "PartyInviteFriend");
        inviteActions.MoveChild(_inviteFriend, 0);
        _partyStatus = GetNode<Label>("%PartyStatus");
        var settings = AddRow((Container)_partyPanel);
        _partyPanel.MoveChild(settings, _partyStatus.GetIndex() + 1);
        _partyMode = AddPicker(settings, "PartyGameplay");
        _partyMode.ItemSelected += _ => UpdatePartyActions(resetCapacity: true);
        _partyCapacity = AddQuantity(settings, "PartyCapacity", "人上限", 2, 8);
        _inviteList = GetNode<OptionButton>("%InviteList");
        _readyParty = GetNode<Button>("%ReadyParty");
        var menu = GetNode<Button>("%PartyMenu");
        _createParty = GetNode<Button>("%CreateParty");
        var invite = GetNode<Button>("%InvitePlayer");
        var accept = GetNode<Button>("%AcceptInvite");
        var decline = GetNode<Button>("%DeclineInvite");
        var leave = GetNode<Button>("%LeaveParty");
        _queuePartyMatch = GetNode<Button>("%QueueMatch");
        var back = GetNode<Button>("%ReturnFromParty");
        var partyWorldActions = AddRow((Container)_partyPanel);
        _partyPanel.MoveChild(partyWorldActions, settings.GetIndex() + 2);
        _sharePartyWorld = AddControlButton(partyWorldActions, "共享个人世界并进入",
            () => Run(SharePartyWorldAsync), "SharePartyWorld");
        _visitPartyWorld = AddControlButton(partyWorldActions, "进入队长世界",
            () => Run(VisitPartyWorldAsync), "VisitPartyWorld");
        _buttons = [.. _buttons, menu, _createParty, invite, accept, decline, _readyParty, leave, _queuePartyMatch, back];
        menu.Pressed += () => Run(async stop =>
        {
            _showParty = true;
            _accountId.Text = _backend!.Session!.Id;
            SetOptions(_partyMode, _modeList.Select(mode => mode.Name ?? ModeName(mode.Key)),
                Array.FindIndex(_modeList, mode => mode.Key == SelectedMode), "暂无玩法");
            UpdatePartyActions(resetCapacity: true);
            UpdatePanels();
            await RefreshPartyAsync(stop);
            _partyFriends = await _backend.FriendsAsync(stop);
            SetOptions(_inviteFriend, new[] { "选择好友" }.Concat(_partyFriends.Select(friend => friend.DisplayName)), 0, "选择好友");
        });
        _createParty.Pressed += () => Run(async stop =>
        {
            if (SelectedPartyMode is not { Capacity: >= 2 } mode)
                return;
            var capacity = Math.Clamp((int)_partyCapacity.Value, 2, Math.Min(8, mode.Capacity));
            await _backend!.CreatePartyAsync(capacity, stop);
            await RefreshPartyAsync(stop);
        });
        invite.Pressed += () => Run(async stop =>
        {
            if (!HasParty(out var party))
                return;
            var account = _inviteAccount.Text.Trim();
            if (account.Length == 0 && _inviteFriend.Selected > 0 && _inviteFriend.Selected <= _partyFriends.Length)
                account = _partyFriends[_inviteFriend.Selected - 1].Id;
            if (account.Length == 0)
            {
                _message.Text = "请选择好友，或填写队友账号 ID。";
                return;
            }
            await _backend!.InviteAsync(party.Id, account, stop);
            _inviteAccount.Clear();
            _inviteFriend.Select(0);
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
        _queuePartyMatch.Pressed += () => Run(QueueMatchAsync);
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
        EnsureLiveSubscription();
        if (_backend?.Session is null || _polling || _busy)
            return;
        var heartbeat = _heartbeatDue <= 0;
        var pollParty = Visible && (_showParty || MatchingActivity || _matchChanged) && _partyPollDue <= 0;
        var pollCommunity = PollingCommunity && _communityPollDue <= 0;
        if (heartbeat || pollParty || pollCommunity)
            PollAsync(heartbeat, pollParty, pollCommunity);
    }

    private async void PollAsync(bool heartbeat, bool pollParty, bool pollCommunity)
    {
        _polling = true;
        try
        {
            if (heartbeat)
            {
                _heartbeatDue = 15;
                await _backend!.HeartbeatAsync(_lifetime.Token);
            }
            if (pollParty && !_busy && Visible)
            {
                _partyPollDue = _liveReady && !MatchingActivity ? 6 : 1.5;
                var backend = _backend!;
                _matchChanged = false;
                if (_showParty)
                    await RefreshPartyAsync(_lifetime.Token);
                else
                {
                    var match = await CurrentActivityMatchAsync(backend, _lifetime.Token);
                    if (ReferenceEquals(backend, _backend) && backend.Session is not null)
                        PresentMatch(match);
                }
            }
            if (pollCommunity && !_busy && PollingCommunity)
            {
                _communityPollDue = _liveReady ? 8 : _community.CurrentTab == ChatTab ? 2 : 4;
                await PollCommunityAsync(_lifetime.Token);
            }
        }
        catch (Exception error) when (IsBackendError(error))
        {
            if (pollParty)
                _matchChanged = true;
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
        var match = await CurrentActivityMatchAsync(backend, stop);
        stop.ThrowIfCancellationRequested();
        if (!ReferenceEquals(backend, _backend) || backend.Session is null)
            return;

        var selected = SelectedInvite()?.Id;
        _party = party;
        _invites = invites;
        SetOptions(_inviteList, invites.Select(item => $"{item.FromName} 邀请你组队"),
            Array.FindIndex(invites, item => item.Id == selected), "暂无邀请");
        _partyStatus.Text = party is null ? "当前没有队伍。" : string.Join("\n", party.Members.Select(member =>
            $"{member.DisplayName}{(party.LeaderId == member.AccountId ? "（队长）" : "")} · " +
            $"{(member.Online ? "在线" : "离线")} · {(member.Ready ? "已准备" : "未准备")}")) +
            $"\n队伍 {party.Members.Length}/{party.Capacity} 人";
        _readyParty.Text = SelfReady() ? "取消准备" : "设为准备";
        UpdatePartyActions();
        PresentMatch(match);
    }

    private BackendMode? SelectedPartyMode => _partyMode.Selected >= 0 && _partyMode.Selected < _modeList.Length
        ? _modeList[_partyMode.Selected] : null;

    private BackendMode? PartyWorldMode => SelectedPartyMode is { PersonalWorld: true } selected ? selected :
        _modeList.FirstOrDefault(mode => mode.PersonalWorld);

    private void UpdatePartyActions(bool resetCapacity = false)
    {
        var maximum = Math.Clamp(SelectedPartyMode?.Capacity ?? 2, 2, 8);
        _partyCapacity.MaxValue = maximum;
        if (resetCapacity)
            _partyCapacity.Value = maximum;
        _partyCapacity.Visible = _createParty.Visible = _party is null && SelectedPartyMode is { Capacity: >= 2 };

        var world = PartyWorldMode;
        var leader = _party is not null && _party.LeaderId == _backend?.Session?.Id;
        _queuePartyMatch.Visible = leader && _activities.Any(activity => activity.Key == SelectedPartyMode?.Key && activity.Multiplayer);
        _sharePartyWorld.Visible = world is not null && leader;
        _visitPartyWorld.Visible = world is not null && _party is not null && !leader;
        if (world is not null)
        {
            var name = world.Name ?? ModeName(world.Key);
            _sharePartyWorld.Text = $"共享{name}并进入";
            _visitPartyWorld.Text = $"进入队长的{name}";
        }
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
        if (CampaignSeatCharacter is not { } character)
        {
            _message.Text = "请先选择角色。";
            return;
        }
        await _backend!.ReadyAsync(party.Id, character.Id, !SelfReady(), stop);
        await RefreshPartyAsync(stop);
    }

    private async Task QueueMatchAsync(CancellationToken stop)
    {
        if (!HasParty(out var party) || SelectedPartyMode is not { } mode)
            return;
        if (party.LeaderId != _backend!.Session!.Id)
        {
            _message.Text = "由队长发起匹配。";
            return;
        }
        await EnterActivityAsync(mode.Key, true, party.Id, stop);
    }
}
