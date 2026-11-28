using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int FriendsTab = 0;
    private const int ChatTab = 1;
    private const int NoticesTab = 2;
    private const int ItemsTab = 3;
    private TabContainer _community = null!;
    private Button _communityBack = null!;
    private BackendGrant? _roomCommunity;
    private bool _showCommunity;
    private bool _changingCommunityTab;
    private bool _communityNeedsRefresh;
    private double _communityPollDue;

    private OptionButton _foundPicker = null!;
    private OptionButton _friendPicker = null!;
    private OptionButton _requestPicker = null!;
    private OptionButton _blockPicker = null!;
    private BackendPublicAccount[] _found = [];
    private BackendPublicAccount[] _friends = [];
    private BackendFriendRequest[] _friendRequests = [];
    private BackendPublicAccount[] _blocks = [];
    private OptionButton _chatScope = null!;
    private OptionButton _chatPeer = null!;
    private RichTextLabel _chatHistory = null!;
    private LineEdit _chatDraft = null!;
    private string? _chatPartyId;
    private (ChatChannel Channel, string Body, string Key)? _pendingChat;
    private ItemList _notices = null!;
    private RichTextLabel _noticeBody = null!;
    private BackendNotification[] _notificationPage = [];

    private void InitializeCommunity()
    {
        _community = new TabContainer
        {
            Name = "CommunityTabs",
            Visible = false,
            CustomMinimumSize = new Vector2(555, 358),
        };
        var content = _message.GetParent();
        content.AddChild(_community);
        content.MoveChild(_community, _message.GetIndex());
        BuildFriends();
        BuildChat();
        BuildNotices();
        BuildItems();
        BuildRankings();
        BuildGuilds();
        BuildTournaments();
        _communityBack = AddControlButton((Container)_back.GetParent(), "返回房间列表",
            () => { _showCommunity = false; UpdatePanels(); }, "CommunityBack");
        _communityBack.Hide();
        var menu = GetNode<Button>("%CommunityMenu");
        _buttons = [.. _buttons, menu];
        menu.Pressed += () => Run(stop => ShowCommunityAsync(null, stop));
        _community.TabChanged += _ =>
        {
            if (_changingCommunityTab)
                return;
            if (_busy)
                _communityNeedsRefresh = true;
            else
                Run(RefreshCommunityAsync);
        };
    }

    internal void OpenCommunityInRoom(BackendGrant grant)
    {
        if (_backend?.Session is not null)
            Run(stop => ShowCommunityAsync(grant, stop));
    }

    private async Task ShowCommunityAsync(BackendGrant? grant, CancellationToken stop)
    {
        _showParty = false;
        _showCommunity = true;
        _roomCommunity = grant;
        SetCommunityTab(grant is null ? FriendsTab : ChatTab);
        if (grant is not null)
            Show();
        UpdatePanels();
        await RefreshCommunityAsync(stop);
    }

    private void SetCommunityTab(int tab)
    {
        _changingCommunityTab = true;
        _community.CurrentTab = tab;
        _changingCommunityTab = false;
    }

    private void ResetCommunity()
    {
        _showCommunity = false;
        _roomCommunity = null;
        _found = _friends = _blocks = [];
        _friendRequests = [];
        _chatFriends = [];
        _chatPartyId = null;
        _guild = null;
        _guilds = [];
        SetOptions(_guildChoices, [], -1, "暂无公会");
        SetGuildApplicationChoices(new([], null), false);
        SetGuildApplicationChoices(new([], null), true);
        PresentGuildApplications();
        ResetGuildModeration();
        _guildRoster.Text = "尚未加入公会。";
        _tournaments = [];
        _tradeFriends = [];
        _tradeBuyers = [];
        _items = [];
        _tradeOffers = [];
        _pendingChat = null;
        _pendingTrade = null;
        _chatDraft.Clear();
        _chatHistory.Clear();
        _notificationPage = [];
        _notices.Clear();
        ShowNotice(-1);
        _wallet.Text = "";
        _ranks.Clear();
        foreach (var picker in new[] { _friendPicker, _chatPeer, _requestPicker, _blockPicker, _tradeFriend, _tradeBuyer, _itemPicker, _tradePicker })
            picker.Clear();
        SetOptions(_foundPicker, [], -1, "搜索结果");
    }

    private Task RefreshCommunityAsync(CancellationToken stop) => _community.CurrentTab switch
    {
        FriendsTab => RefreshFriendsAsync(stop),
        ChatTab => OpenChatAsync(stop),
        NoticesTab => RefreshNoticesAsync(stop),
        ItemsTab => OpenItemsAsync(stop),
        GuildTab => RefreshGuildsAsync(stop),
        TournamentTab => RefreshTournamentsAsync(stop),
        _ => OpenRankingsAsync(stop),
    };

    private bool PollingCommunity => Visible && _showCommunity && _community.CurrentTab is ChatTab or NoticesTab or GuildTab;

    private Task PollCommunityAsync(CancellationToken stop) => _community.CurrentTab switch
    {
        ChatTab => RefreshChatAsync(stop),
        GuildTab => RefreshGuildsAsync(false, stop),
        _ => RefreshNoticesAsync(stop),
    };

    private VBoxContainer AddCommunityTab(string title)
    {
        var page = new VBoxContainer { Name = title };
        page.AddThemeConstantOverride("separation", 7);
        _community.AddChild(page);
        return page;
    }

    private Button AddControlButton(Container row, string title, Action click, string name = "")
    {
        var button = new Button { Text = title };
        if (name.Length > 0)
            button.Name = name;
        row.AddChild(button);
        button.Pressed += click;
        _buttons = [.. _buttons, button];
        return button;
    }

    private static HBoxContainer AddRow(Container page)
    {
        var row = new HBoxContainer();
        page.AddChild(row);
        return row;
    }

    private OptionButton AddPicker(Container row, string name)
    {
        var picker = new OptionButton
        {
            Name = name,
            SizeFlagsHorizontal = SizeFlags.ExpandFill,
            FitToLongestItem = false,
            TextOverrunBehavior = TextServer.OverrunBehavior.TrimEllipsis,
        };
        row.AddChild(picker);
        _buttons = [.. _buttons, picker];
        return picker;
    }

    private static LineEdit AddField(Container row, string name, string placeholder, int maxLength)
    {
        var field = new LineEdit
        {
            Name = name,
            PlaceholderText = placeholder,
            MaxLength = maxLength,
            SizeFlagsHorizontal = SizeFlags.ExpandFill,
        };
        row.AddChild(field);
        return field;
    }

    private static T? Picked<T>(OptionButton picker, T[] items) where T : class =>
        picker.Selected >= 0 && picker.Selected < items.Length ? items[picker.Selected] : null;

    private static void SetAccounts(OptionButton picker, BackendPublicAccount[] accounts, string? current, string empty) =>
        SetOptions(picker, accounts.Select(account => $"{account.DisplayName} · {(account.Online ? "在线" : "离线")}"),
            Array.FindIndex(accounts, account => account.Id == current), empty);

    private void BuildFriends()
    {
        var tab = AddCommunityTab("好友");
        var search = AddRow(tab);
        var query = AddField(search, "FriendSearch", "搜索玩家昵称", 32);
        AddControlButton(search, "搜索", () => Run(async stop =>
        {
            var result = await _backend!.SearchAccountsAsync(query.Text.Trim(), stop);
            stop.ThrowIfCancellationRequested();
            _found = result;
            SetAccounts(_foundPicker, result, null, "没有匹配的玩家");
        }), "FindFriends");
        var matches = AddRow(tab);
        _foundPicker = AddPicker(matches, "FoundAccounts");
        SetOptions(_foundPicker, [], -1, "搜索结果");
        AddControlButton(matches, "申请好友", () => Run(stop => ManageFriendAsync(Picked(_foundPicker, _found)?.Id,
            _backend!.RequestFriendAsync, stop)), "RequestFriend");
        AddControlButton(matches, "屏蔽搜索结果", () => Run(stop => ManageFriendAsync(Picked(_foundPicker, _found)?.Id,
            _backend!.BlockAsync, stop)));

        var friends = AddRow(tab);
        _friendPicker = AddPicker(friends, "Friends");
        AddControlButton(friends, "私聊", () => Run(async stop =>
        {
            if (Picked(_friendPicker, _friends) is not { } friend)
                return;
            SetCommunityTab(ChatTab);
            await OpenChatAsync(stop, friend.Id);
        }));
        AddControlButton(friends, "移除好友", () => Run(stop => ManageFriendAsync(Picked(_friendPicker, _friends)?.Id,
            _backend!.RemoveFriendAsync, stop)));
        AddControlButton(friends, "屏蔽好友", () => Run(stop => ManageFriendAsync(Picked(_friendPicker, _friends)?.Id,
            _backend!.BlockAsync, stop)));

        var requests = AddRow(tab);
        _requestPicker = AddPicker(requests, "FriendRequests");
        AddControlButton(requests, "同意", () => Run(stop => ReplyFriendAsync(true, stop)), "AcceptFriend");
        AddControlButton(requests, "撤销或拒绝", () => Run(stop => ReplyFriendAsync(false, stop)));
        var blocks = AddRow(tab);
        _blockPicker = AddPicker(blocks, "BlockedAccounts");
        AddControlButton(blocks, "解除屏蔽", () => Run(stop => ManageFriendAsync(Picked(_blockPicker, _blocks)?.Id,
            _backend!.UnblockAsync, stop)));
        AddControlButton(tab, "刷新好友", () => Run(RefreshFriendsAsync), "RefreshFriends");
    }

    private async Task RefreshFriendsAsync(CancellationToken stop)
    {
        var friends = await _backend!.FriendsAsync(stop);
        var requests = await _backend.FriendRequestsAsync(stop);
        var blocks = await _backend.BlocksAsync(stop);
        stop.ThrowIfCancellationRequested();
        var friend = Picked(_friendPicker, _friends)?.Id;
        var request = Picked(_requestPicker, _friendRequests)?.Id;
        var block = Picked(_blockPicker, _blocks)?.Id;
        _friends = friends;
        _friendRequests = requests;
        _blocks = blocks;
        var found = Picked(_foundPicker, _found)?.Id;
        _found = _found.Where(account => !blocks.Any(blocked => blocked.Id == account.Id)).ToArray();
        SetAccounts(_foundPicker, _found, found, "搜索结果");
        var me = _backend.Session!.Id;
        SetAccounts(_friendPicker, friends, friend, "暂无好友");
        SetOptions(_requestPicker, requests.Select(item => item.To == me ? $"{item.Name} 请求添加你" : $"等待 {item.Name} 同意"),
            Array.FindIndex(requests, item => item.Id == request), "暂无好友申请");
        SetOptions(_blockPicker, blocks.Select(account => account.DisplayName),
            Array.FindIndex(blocks, account => account.Id == block), "暂无屏蔽账号");
    }

    private Task ReplyFriendAsync(bool accept, CancellationToken stop)
    {
        var request = Picked(_requestPicker, _friendRequests);
        if (request is null || accept && request.To != _backend!.Session!.Id)
        {
            _message.Text = "请选择收到的好友申请。";
            return Task.CompletedTask;
        }
        var peer = request.To == _backend!.Session!.Id ? request.From : request.To;
        return ManageFriendAsync(peer, accept ? _backend.AcceptFriendAsync : _backend.RemoveFriendRequestAsync, stop);
    }

    private async Task ManageFriendAsync(string? account, Func<string, CancellationToken, Task> operation, CancellationToken stop)
    {
        if (account is null)
        {
            _message.Text = "先选择一个玩家。";
            return;
        }
        await operation(account, stop);
        await RefreshFriendsAsync(stop);
    }

    private void BuildChat()
    {
        var tab = AddCommunityTab("聊天");
        var controls = AddRow(tab);
        _chatScope = AddPicker(controls, "ChatScope");
        _chatPeer = AddPicker(controls, "ChatPeer");
        _chatScope.ItemSelected += _ => Run(ChangeChatAsync);
        _chatPeer.ItemSelected += _ => Run(ChangeChatAsync);
        _chatHistory = new RichTextLabel
        {
            Name = "ChatHistory",
            SizeFlagsVertical = SizeFlags.ExpandFill,
            SelectionEnabled = true,
            ScrollFollowing = true,
        };
        tab.AddChild(_chatHistory);
        var composer = AddRow(tab);
        _chatDraft = AddField(composer, "ChatBody", "输入消息", 512);
        _chatDraft.TextSubmitted += _ => Run(SendChatAsync);
        AddControlButton(composer, "发送", () => Run(SendChatAsync), "SendChat");
    }

    private async Task OpenChatAsync(CancellationToken stop, string? privatePeer = null)
    {
        _chatHistory.Clear();
        _chatFriends = await _backend!.FriendsAsync(stop);
        _chatPartyId = (await _backend.PartyAsync(stop))?.Id;
        _guild = await _backend.CurrentGuildAsync(stop);
        stop.ThrowIfCancellationRequested();
        SetOptions(_chatScope, _roomCommunity is null ? ["全局", "私聊", "队伍", "公会"] : ["全局", "私聊", "队伍", "房间", "公会"],
            privatePeer is not null ? 1 : _roomCommunity is not null ? 3 : 0, "");
        SetAccounts(_chatPeer, _chatFriends, privatePeer, "暂无好友");
        await ChangeChatAsync(stop);
    }

    private BackendPublicAccount[] _chatFriends = [];
    private sealed record ChatChannel(string Scope, string Key, string Character = "");

    private ChatChannel? SelectedChat() => _chatScope.Selected switch
    {
        0 => new("world", "global"),
        1 when Picked(_chatPeer, _chatFriends) is { } peer => new("direct", peer.Id),
        2 when _chatPartyId is { } party => new("party", party),
        3 when _roomCommunity is { } room => new("room", room.Room.Id, room.CharacterId),
        3 or 4 when _guild is { } guild => new("guild", guild.Id),
        _ => null,
    };

    private Task ChangeChatAsync(CancellationToken stop)
    {
        _chatHistory.Clear();
        _chatPeer.Visible = _chatScope.Selected == 1;
        _communityPollDue = 2;
        return RefreshChatAsync(stop);
    }

    private async Task RefreshChatAsync(CancellationToken stop)
    {
        var channel = SelectedChat();
        if (channel is null)
        {
            _chatHistory.Text = _chatScope.Selected == 1 ? "添加好友后可私聊。" :
                _chatScope.Selected == 2 ? "先加入队伍。" : "先加入公会。";
            return;
        }
        var backend = _backend!;
        var messages = await backend.ChatHistoryAsync(channel.Scope, channel.Key, channel.Character, stop: stop);
        stop.ThrowIfCancellationRequested();
        if (!ReferenceEquals(backend, _backend) || !PollingCommunity || _community.CurrentTab != ChatTab || channel != SelectedChat())
            return;
        var text = messages.Length == 0 ? "暂无消息。" :
            string.Join("\n", messages.Select(item => $"{item.CreatedAt.ToLocalTime():HH:mm}  {item.SenderName}  {item.Body}"));
        if (text != _chatHistory.Text)
            _chatHistory.Text = text;
    }

    private async Task SendChatAsync(CancellationToken stop)
    {
        var body = _chatDraft.Text.Trim();
        if (SelectedChat() is not { } channel || body.Length == 0)
        {
            _message.Text = "选择频道并输入消息。";
            return;
        }
        if (_pendingChat is not { } pending || pending.Channel != channel || pending.Body != body)
            _pendingChat = pending = (channel, body, Guid.NewGuid().ToString("N"));
        await _backend!.SendChatAsync(channel.Scope, channel.Key, body, pending.Key, channel.Character, stop);
        stop.ThrowIfCancellationRequested();
        _pendingChat = null;
        if (_chatDraft.Text.Trim() == body)
            _chatDraft.Clear();
        await RefreshChatAsync(stop);
    }

    private void BuildNotices()
    {
        var tab = AddCommunityTab("通知");
        _notices = new ItemList { Name = "UnreadNotices", SizeFlagsVertical = SizeFlags.ExpandFill };
        tab.AddChild(_notices);
        _noticeBody = new RichTextLabel
        {
            Name = "NoticeBody", CustomMinimumSize = new Vector2(0, 76), Visible = false,
        };
        tab.AddChild(_noticeBody);
        _notices.ItemSelected += index => ShowNotice((int)index);
        AddControlButton(tab, "将选中通知标为已读", () => Run(async stop =>
        {
            var selection = _notices.GetSelectedItems();
            if (selection.Length == 0)
                return;
            await _backend!.ReadNotificationAsync(_notificationPage[selection[0]].Id, stop);
            await RefreshNoticesAsync(stop);
        }), "ReadNotice");
    }

    private async Task RefreshNoticesAsync(CancellationToken stop)
    {
        var backend = _backend!;
        var items = await backend.NotificationsAsync(unread: true, stop: stop);
        stop.ThrowIfCancellationRequested();
        if (!ReferenceEquals(backend, _backend) || _community.CurrentTab != NoticesTab)
            return;
        var selected = _notices.GetSelectedItems();
        ulong id = selected.Length == 0 ? 0 : _notificationPage[selected[0]].Id;
        _notificationPage = items;
        _notices.Clear();
        ShowNotice(-1);
        for (int index = 0; index < items.Length; index++)
        {
            var notice = items[index];
            var title = notice.ReadAnnouncement()?.Title ?? NoticeTitle(notice.Kind);
            _notices.AddItem($"{notice.CreatedAt.ToLocalTime():MM-dd HH:mm} · {title}");
            if (notice.Id == id)
            {
                _notices.Select(index);
                ShowNotice(index);
            }
        }
    }

    private void ShowNotice(int index)
    {
        var notice = (uint)index < (uint)_notificationPage.Length ? _notificationPage[index] : null;
        var body = notice?.ReadAnnouncement()?.Body;
        if (notice?.ReadGuildApplication() is { GuildName: { Length: > 0 } guild } application)
        {
            var applicant = application.DisplayName is { Length: > 0 } name ? name : "有玩家";
            body = notice.Kind switch
            {
                "guild_application" => $"{applicant}申请加入「{guild}」。",
                "guild_application_approved" => $"你已加入「{guild}」。",
                "guild_application_rejected" => $"「{guild}」拒绝了你的入会申请。",
                _ => body,
            };
        }
        if (notice?.ReadGuildBan() is { } ban)
        {
            var name = ban.GuildName ?? ban.GuildId ?? "该公会";
            body = ban.ExpiresAt is { } until
                ? $"你已被「{name}」封禁至 {until.LocalDateTime:yyyy-MM-dd HH:mm}。"
                : $"你已被「{name}」永久封禁。";
        }
        _noticeBody.Text = body ?? "";
        _noticeBody.Visible = body is not null;
    }

    private static string NoticeTitle(string kind) => kind switch
    {
        "friend_request" => "收到好友申请",
        "friend_accepted" => "好友申请已通过",
        "party_invite" => "收到组队邀请",
        "direct_message" => "收到私聊消息",
        "battle_reward" => "战斗奖励已到账",
        "asset_grant" => "补发资产已到账",
        "guild_invite" => "收到公会邀请",
        "guild_joined" => "已加入公会",
        "guild_application" => "收到公会入会申请",
        "guild_application_approved" => "公会申请已通过",
        "guild_application_rejected" => "公会申请未通过",
        "guild_banned" => "公会封禁通知",
        "tournament_reward" => "赛事奖励已到账",
        "trade_offer" => "收到交易报价",
        "announcement" => "收到公告",
        _ => "收到通知",
    };
}
