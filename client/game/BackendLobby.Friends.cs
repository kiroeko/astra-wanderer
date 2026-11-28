using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private enum FriendView { Friends, Suggestions, Outgoing, Blocked, Search }

    private const int FriendPageSize = 20;
    private const int FriendBatchLimit = 64;
    private LineEdit _friendSearch = null!;
    private OptionButton _friendView = null!, _friendRequests = null!;
    private ItemList _friendDirectory = null!;
    private Button _requestFriends = null!, _removeFriends = null!, _blockFriends = null!, _unblockFriend = null!;
    private Button _chatWithFriend = null!, _moreFriends = null!, _moreFriendRequests = null!;
    private string _friendQuery = "";
    private BackendPublicAccount[] _directoryAccounts = [];
    private BackendSocialRelationPage _incomingFriends = new([], null);
    private string? _friendCursor;

    private FriendView CurrentFriendView => (FriendView)_friendView.Selected;

    private void BuildFriends()
    {
        var tab = AddCommunityTab("好友");
        var search = AddRow(tab);
        _friendSearch = AddField(search, "FriendSearch", "搜索玩家昵称", 32);
        _friendSearch.TextSubmitted += _ => Run(SearchFriendsAsync);
        AddControlButton(search, "搜索", () => Run(SearchFriendsAsync), "FindFriends");

        var browse = AddRow(tab);
        _friendView = AddPicker(browse, "FriendDirectoryView");
        _buttons = [.. _buttons, _friendView];
        SetOptions(_friendView, ["我的好友", "好友推荐", "已发申请", "屏蔽名单", "搜索结果"], 0, "");
        _friendView.ItemSelected += _ => Run(async stop =>
        {
            PresentFriendDirectory([], null, false);
            await LoadFriendDirectoryAsync(false, stop);
        });
        AddControlButton(browse, "刷新", () => Run(RefreshFriendsAsync), "RefreshFriends");

        _friendDirectory = new ItemList
        {
            Name = "Friends", SelectMode = ItemList.SelectModeEnum.Multi,
            SizeFlagsVertical = SizeFlags.ExpandFill,
            TooltipText = "按 Ctrl 或 Shift 多选玩家",
        };
        tab.AddChild(_friendDirectory);
        var actions = AddRow(tab);
        _chatWithFriend = AddControlButton(actions, "私聊", () => Run(ChatWithFriendAsync), "ChatWithFriend");
        _requestFriends = AddControlButton(actions, "申请好友", () => Run(stop => ChangeSelectedFriendsAsync(
            _backend!.RequestFriendsAsync, "已发送好友申请。", stop)), "RequestFriend");
        _removeFriends = AddControlButton(actions, "移除好友", () => Run(stop => ChangeSelectedFriendsAsync(
            _backend!.RemoveFriendsAsync, CurrentFriendView == FriendView.Outgoing ? "已撤回选中的申请。" : "已移除选中的好友。",
            stop)), "RemoveFriends");
        _blockFriends = AddControlButton(actions, "屏蔽选中玩家", () => Run(stop => ChangeSelectedFriendsAsync(
            _backend!.BlockAccountsAsync, "已屏蔽选中的玩家。", stop)), "BlockFriends");
        _unblockFriend = AddControlButton(actions, "解除屏蔽", () => Run(UnblockFriendAsync), "UnblockFriend");
        _moreFriends = AddControlButton(actions, "加载更多", () => Run(stop => LoadFriendDirectoryAsync(true, stop)), "MoreFriends");

        var requests = AddRow(tab);
        requests.AddChild(new Label { Text = "收到的申请" });
        _friendRequests = AddPicker(requests, "FriendRequests");
        AddControlButton(requests, "同意", () => Run(stop => ReplyFriendAsync(true, stop)), "AcceptFriend");
        AddControlButton(requests, "拒绝", () => Run(stop => ReplyFriendAsync(false, stop)), "RejectFriend");
        _moreFriendRequests = AddControlButton(requests, "更多", () => Run(stop => LoadIncomingFriendsAsync(true, stop)),
            "MoreFriendRequests");

        ResetFriendDirectory();
    }

    private void ResetFriendDirectory()
    {
        _friendSearch.Clear();
        _friendQuery = "";
        _friendView.Select((int)FriendView.Friends);
        PresentFriendDirectory([], null, false);
        PresentIncomingFriends(new([], null), false);
    }

    private Task RefreshFriendsAsync(CancellationToken stop) =>
        Task.WhenAll(LoadFriendDirectoryAsync(false, stop), LoadIncomingFriendsAsync(false, stop));

    private async Task SearchFriendsAsync(CancellationToken stop)
    {
        var query = _friendSearch.Text.Trim();
        if (query.Length == 0)
        {
            _message.Text = "请输入玩家昵称。";
            return;
        }
        var accounts = await _backend!.SearchAccountsAsync(query, stop);
        stop.ThrowIfCancellationRequested();
        _friendQuery = query;
        _friendView.Select((int)FriendView.Search);
        PresentFriendDirectory(accounts, null, false);
    }

    private async Task LoadFriendDirectoryAsync(bool append, CancellationToken stop)
    {
        if (append && _friendCursor is null)
            return;

        var backend = _backend!;
        var after = append ? _friendCursor! : "";
        BackendPublicAccount[] accounts;
        string? next = null;
        switch (CurrentFriendView)
        {
            case FriendView.Search:
                accounts = _friendQuery.Length == 0 ? [] : await backend.SearchAccountsAsync(_friendQuery, stop);
                break;
            case FriendView.Suggestions:
                var suggestions = await backend.FriendSuggestionsAsync(after, FriendPageSize, stop);
                accounts = suggestions.Suggestions;
                next = suggestions.NextCursor;
                break;
            default:
                var state = CurrentFriendView switch { FriendView.Outgoing => "outgoing", FriendView.Blocked => "blocked", _ => "friend" };
                var relations = await backend.SocialRelationsAsync(state, after, FriendPageSize, stop);
                accounts = relations.Relations.Select(relation => relation.Account).ToArray();
                next = relations.NextCursor;
                break;
        }
        stop.ThrowIfCancellationRequested();
        PresentFriendDirectory(accounts, next, append);
    }

    private void PresentFriendDirectory(BackendPublicAccount[] next, string? cursor, bool append)
    {
        var selected = append ? SelectedFriendAccounts() : [];
        _directoryAccounts = append ? [.. _directoryAccounts, .. next] : next;
        _friendCursor = cursor;
        _friendDirectory.Clear();

        var view = CurrentFriendView;
        foreach (var account in _directoryAccounts)
        {
            var label = view is FriendView.Friends or FriendView.Search
                ? $"{account.DisplayName} · {(account.Online ? "在线" : "离线")}" : account.DisplayName;
            var index = _friendDirectory.AddItem(label);
            if (selected.Contains(account.Id))
                _friendDirectory.Select(index, false);
        }
        if (_directoryAccounts.Length == 0)
        {
            var empty = view switch
            {
                FriendView.Suggestions => "暂无好友推荐",
                FriendView.Outgoing => "暂无已发申请",
                FriendView.Blocked => "暂无屏蔽账号",
                FriendView.Search => _friendQuery.Length == 0 ? "输入昵称搜索玩家" : "没有匹配的玩家",
                _ => "暂无好友",
            };
            _friendDirectory.SetItemSelectable(_friendDirectory.AddItem(empty), false);
        }
        _chatWithFriend.Visible = view == FriendView.Friends;
        _requestFriends.Visible = view is FriendView.Suggestions or FriendView.Search;
        _removeFriends.Visible = view is FriendView.Friends or FriendView.Outgoing;
        _removeFriends.Text = view == FriendView.Outgoing ? "撤回选中申请" : "移除选中好友";
        _blockFriends.Visible = view != FriendView.Blocked;
        _unblockFriend.Visible = view == FriendView.Blocked;
        _moreFriends.Visible = cursor is not null;
    }

    private async Task LoadIncomingFriendsAsync(bool append, CancellationToken stop)
    {
        if (append && _incomingFriends.NextCursor is null)
            return;
        var after = append ? _incomingFriends.NextCursor! : "";
        var page = await _backend!.SocialRelationsAsync("incoming", after, FriendPageSize, stop);
        stop.ThrowIfCancellationRequested();
        PresentIncomingFriends(page, append);
    }

    private void PresentIncomingFriends(BackendSocialRelationPage page, bool append)
    {
        var selected = Picked(_friendRequests, _incomingFriends.Relations)?.Account.Id;
        _incomingFriends = append ? page with { Relations = [.. _incomingFriends.Relations, .. page.Relations] } : page;
        var requests = _incomingFriends.Relations;
        SetOptions(_friendRequests, requests.Select(relation => relation.Account.DisplayName),
            Array.FindIndex(requests, relation => relation.Account.Id == selected), "暂无收到的申请");
        _moreFriendRequests.Visible = page.NextCursor is not null;
        if (append && page.Relations.Length > 0)
            _friendRequests.Select(requests.Length - page.Relations.Length);
    }

    private string[] SelectedFriendAccounts() => _friendDirectory.GetSelectedItems()
        .Where(index => index >= 0 && index < _directoryAccounts.Length)
        .Select(index => _directoryAccounts[index].Id).ToArray();

    private async Task ChangeSelectedFriendsAsync(Func<IReadOnlyList<string>, CancellationToken, Task> operation, string success,
        CancellationToken stop)
    {
        var accounts = SelectedFriendAccounts();
        if (accounts.Length is < 1 or > FriendBatchLimit)
        {
            _message.Text = "请选择 1 至 64 名玩家。";
            return;
        }
        await operation(accounts, stop);
        await RefreshFriendsAsync(stop);
        _message.Text = success;
    }

    private async Task ReplyFriendAsync(bool accept, CancellationToken stop)
    {
        if (Picked(_friendRequests, _incomingFriends.Relations) is not { } request)
        {
            _message.Text = "请选择收到的好友申请。";
            return;
        }
        Func<string, CancellationToken, Task> change = accept ? _backend!.AcceptFriendAsync : _backend!.RemoveFriendRequestAsync;
        await change(request.Account.Id, stop);
        await RefreshFriendsAsync(stop);
    }

    private async Task ChatWithFriendAsync(CancellationToken stop)
    {
        if (SelectedFriendAccounts() is not [var account])
        {
            _message.Text = "请选择一名好友私聊。";
            return;
        }
        SetCommunityTab(ChatTab);
        await OpenChatAsync(stop, account);
    }

    private async Task UnblockFriendAsync(CancellationToken stop)
    {
        if (SelectedFriendAccounts() is not [var account])
        {
            _message.Text = "请选择一名玩家解除屏蔽。";
            return;
        }
        await _backend!.UnblockAsync(account, stop);
        await RefreshFriendsAsync(stop);
        _message.Text = "已解除屏蔽。";
    }
}
