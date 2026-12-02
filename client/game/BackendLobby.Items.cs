using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private Label _wallet = null!;
    private Label _pendingInventory = null!;
    private ItemList _walletBalances = null!;
    private OptionButton _itemPicker = null!;
    private OptionButton _tradeFriend = null!;
    private OptionButton _tradeBuyer = null!;
    private OptionButton _tradePicker = null!;
    private SpinBox _tradeQuantity = null!;
    private SpinBox _tradePrice = null!;
    private BackendItem[] _items = [];
    private readonly Dictionary<Guid, (string Character, BackendItem Item)> _pendingItems = [];
    private BackendPublicAccount[] _tradeFriends = [];
    private BackendPublicCharacter[] _tradeBuyers = [];
    private BackendTrade[] _tradeOffers = [];
    private (TradeDraft Draft, string Key)? _pendingTrade;
    private sealed record TradeDraft(string Seller, string Buyer, BackendItem Item, long Price);

    private OptionButton _rankMode = null!;
    private OptionButton _rankSeason = null!;
    private ItemList _ranks = null!;
    private BackendSeason[] _seasons = [];
    private string _nextRank = "";
    private Button _moreRanks = null!;

    private BackendCharacter? CommunityCharacter() => _roomCommunity is { } grant
        ? _characterList.FirstOrDefault(item => item.Id == grant.CharacterId)
        : SelectedCharacter();

    private void BuildItems()
    {
        var tab = AddCommunityTab("背包与交易");
        _wallet = new Label { Name = "Wallet" };
        tab.AddChild(_wallet);
        _walletBalances = new ItemList { Name = "WalletBalances", CustomMinimumSize = new Vector2(0, 76) };
        _walletBalances.Hide();
        tab.AddChild(_walletBalances);
        _pendingInventory = new Label { Name = "PendingInventory", Visible = false, AutowrapMode = TextServer.AutowrapMode.WordSmart };
        tab.AddChild(_pendingInventory);
        BuildInventoryTools(tab);
        var recipient = AddRow(tab);
        _tradeFriend = AddPicker(recipient, "TradeFriend");
        _tradeBuyer = AddPicker(recipient, "TradeBuyer");
        _tradeFriend.ItemSelected += _ => Run(RefreshTradeBuyersAsync);
        var stock = AddRow(tab);
        _itemPicker = AddPicker(stock, "ItemStacks");
        _tradeQuantity = AddQuantity(stock, "TradeQuantity", "数量", 1, 1_000_000);
        _tradePrice = AddQuantity(stock, "TradePrice", "金币", 0, 1_000_000_000);
        AddControlButton(stock, "发出报价", () => Run(OfferTradeAsync), "OfferTrade");
        _tradePicker = AddPicker(tab, "TradeOffers");
        var tradeActions = AddRow(tab);
        AddControlButton(tradeActions, "按报价购买", () => Run(stop => ReplyTradeAsync(true, stop)), "AcceptTrade");
        AddControlButton(tradeActions, "撤回我的报价", () => Run(stop => ReplyTradeAsync(false, stop)), "CancelTrade");
        AddControlButton(tradeActions, "刷新", () => Run(OpenItemsAsync), "RefreshItems");
    }

    private static SpinBox AddQuantity(Container row, string name, string title, int minimum, int maximum)
    {
        var number = new SpinBox
        {
            Name = name,
            MinValue = minimum,
            MaxValue = maximum,
            Step = 1,
            Value = minimum,
            Suffix = title,
            CustomMinimumSize = new Vector2(111, 0),
        };
        row.AddChild(number);
        return number;
    }

    private async Task OpenItemsAsync(CancellationToken stop)
    {
        var friend = Picked(_tradeFriend, _tradeFriends)?.Id;
        _tradeFriends = await _backend!.FriendsAsync(stop);
        stop.ThrowIfCancellationRequested();
        SetAccounts(_tradeFriend, _tradeFriends, friend, "报价对象（好友）");
        await RefreshTradeBuyersAsync(stop);
        await RefreshItemsAsync(stop);
        if (CommunityCharacter() is not null)
            await LoadBackpackMailAsync(false, stop);
    }

    private async Task RefreshTradeBuyersAsync(CancellationToken stop)
    {
        var selected = Picked(_tradeBuyer, _tradeBuyers)?.Id;
        _tradeBuyers = Picked(_tradeFriend, _tradeFriends) is { } friend
            ? await _backend!.FriendCharactersAsync(friend.Id, stop)
            : [];
        stop.ThrowIfCancellationRequested();
        SetOptions(_tradeBuyer, _tradeBuyers.Select(item => item.Name), Array.FindIndex(_tradeBuyers, item => item.Id == selected), "无可交易角色");
    }

    private async Task RefreshItemsAsync(CancellationToken stop)
    {
        ShowPendingInventory();
        var item = Picked(_itemPicker, _items)?.Key;
        var trade = Picked(_tradePicker, _tradeOffers)?.Id;
        var character = CommunityCharacter();
        if (character is null)
        {
            _wallet.Text = "先创建并选择一个角色。";
            _walletBalances.Hide();
            _walletBalances.Clear();
            _items = [];
            _tradeOffers = [];
            ShowBackpack(null);
        }
        else
        {
            var bag = await _backend!.BackpackAsync(stop);
            var offers = await _backend.TradesAsync(character.Id, stop);
            stop.ThrowIfCancellationRequested();
            _wallet.Text = "共享背包";
            _walletBalances.Clear();
            _walletBalances.AddItem($"{bag.Currencies.GetValueOrDefault("gold")} 金币", selectable: false);
            foreach (var (key, balance) in bag.Currencies.OrderBy(currency => currency.Key, StringComparer.Ordinal))
            {
                if (key != "gold")
                    _walletBalances.AddItem($"{key} · {balance}", selectable: false);
            }
            _walletBalances.Show();
            _items = bag.Items.Select(item => new BackendItem(item.Key, item.Quantity)).ToArray();
            _tradeOffers = offers;
            ShowBackpack(bag);
        }
        SetOptions(_itemPicker, _items.Select(stack => $"{stack.Key} × {stack.Quantity}"),
            Array.FindIndex(_items, stack => stack.Key == item), "背包为空");
        SetOptions(_tradePicker, _tradeOffers.Select(offer => TradeLabel(offer, character?.Id)),
            Array.FindIndex(_tradeOffers, offer => offer.Id == trade), "暂无交易报价");
    }

    internal Guid BeginItemAcquisition(string character, BackendItem? item)
    {
        if (item is null)
            return Guid.Empty;
        var key = Guid.NewGuid();
        _pendingItems.Add(key, (character, item));
        ShowPendingInventory();
        return key;
    }

    internal void FinishItemAcquisition(Guid key, bool confirmed)
    {
        if (!_pendingItems.Remove(key, out var pending) || _lifetime.IsCancellationRequested)
            return;
        ShowPendingInventory();
        if (confirmed)
            NotifyInventoryChanged(pending.Character);
    }

    internal void NotifyInventoryChanged(string character)
    {
        if (!Visible || !_showCommunity || _community.CurrentTab != ItemsTab || CommunityCharacter()?.Id != character)
            return;
        if (_busy)
            _communityNeedsRefresh = true;
        else
            Run(RefreshItemsAsync);
    }

    private void ShowPendingInventory()
    {
        var character = CommunityCharacter()?.Id;
        var lines = _pendingItems.Values.Where(pending => pending.Character == character)
            .GroupBy(pending => pending.Item.Key)
            .Select(stack => $"{stack.Key} × {stack.Sum(pending => pending.Item.Quantity)}");
        var summary = string.Join("、", lines);
        _pendingInventory.Text = summary.Length == 0 ? "" : $"待确认 · {summary}";
        _pendingInventory.Visible = summary.Length != 0;
    }

    private async Task<T> ConfirmItemAcquisitionAsync<T>(Func<BackendClient, CancellationToken, Task<T>> send)
    {
        var backend = _backend!;
        using var timeout = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token);
        timeout.CancelAfter(TimeSpan.FromSeconds(8));
        try
        {
            return await send(backend, timeout.Token);
        }
        catch (Exception error) when (!timeout.IsCancellationRequested && ReferenceEquals(backend, _backend) &&
            (error is HttpRequestException or TaskCanceledException ||
             error is BackendException { Status: System.Net.HttpStatusCode.RequestTimeout } ||
             error is BackendException failure && (int)failure.Status >= 500))
        {
            await Task.Delay(125, timeout.Token);
            return await send(backend, timeout.Token);
        }
    }

    private static string TradeLabel(BackendTrade offer, string? character)
    {
        var direction = offer.SellerId == character ? "卖出" : "买入";
        var status = offer.Status switch
        {
            "open" => "待接受",
            "accepted" => "已成交",
            "cancelled" => "已撤回",
            "expired" => "已过期",
            _ => offer.Status,
        };
        return $"{direction} · {offer.Item.Key} × {offer.Item.Quantity} · {offer.Price} 金币 · {status}";
    }

    private async Task OfferTradeAsync(CancellationToken stop)
    {
        if (CommunityCharacter() is not { } character || Picked(_tradeBuyer, _tradeBuyers) is not { } buyer ||
            Picked(_itemPicker, _items) is not { } stack || _tradeQuantity.Value > stack.Quantity)
        {
            _message.Text = "选择买方角色、物品和背包内可用数量。";
            return;
        }
        var item = new BackendItem(stack.Key, (long)_tradeQuantity.Value);
        var draft = new TradeDraft(character.Id, buyer.Id, item, (long)_tradePrice.Value);
        if (_pendingTrade is not { } pending || pending.Draft != draft)
            _pendingTrade = pending = (draft, Guid.NewGuid().ToString("N"));
        await _backend!.OfferTradeAsync(draft.Seller, draft.Buyer, draft.Item, draft.Price, pending.Key, stop);
        _pendingTrade = null;
        await RefreshItemsAsync(stop);
    }

    private async Task ReplyTradeAsync(bool accept, CancellationToken stop)
    {
        var offer = Picked(_tradePicker, _tradeOffers);
        var character = CommunityCharacter()?.Id;
        if (offer is null || offer.Status != "open" || character != (accept ? offer.BuyerId : offer.SellerId))
        {
            _message.Text = accept ? "选择发给当前角色的待成交报价。" : "选择当前角色发出的待成交报价。";
            return;
        }
        if (accept)
            await _backend!.AcceptTradeAsync(offer.Id, stop);
        else
            await _backend!.CancelTradeAsync(offer.Id, stop);
        await RefreshItemsAsync(stop);
    }

    private void BuildRankings()
    {
        var tab = AddCommunityTab("排行榜");
        var filters = AddRow(tab);
        _rankMode = AddPicker(filters, "RankMode");
        _rankSeason = AddPicker(filters, "RankSeason");
        _rankMode.ItemSelected += _ => Run(RefreshSeasonsAsync);
        _rankSeason.ItemSelected += _ => Run(stop => LoadRanksAsync(false, stop));
        _ranks = new ItemList { Name = "Leaderboard", SizeFlagsVertical = SizeFlags.ExpandFill };
        tab.AddChild(_ranks);
        var actions = AddRow(tab);
        AddControlButton(actions, "刷新", () => Run(stop => LoadRanksAsync(false, stop)));
        _moreRanks = AddControlButton(actions, "加载更多", () => Run(stop => LoadRanksAsync(true, stop)));
        _moreRanks.Hide();
    }

    private Task OpenRankingsAsync(CancellationToken stop)
    {
        SetOptions(_rankMode, _modeList.Select(item => ModeName(item.Key)),
            Array.FindIndex(_modeList, item => item.Key == SelectedMode), "暂无玩法");
        return RefreshSeasonsAsync(stop);
    }

    private async Task RefreshSeasonsAsync(CancellationToken stop)
    {
        if (Picked(_rankMode, _modeList) is not { } mode)
            return;
        _seasons = await _backend!.SeasonsAsync(mode.Key, stop);
        stop.ThrowIfCancellationRequested();
        SetOptions(_rankSeason, new[] { "总榜" }.Concat(_seasons.Select(item => item.Name)), 0, "");
        await LoadRanksAsync(false, stop);
    }

    private async Task LoadRanksAsync(bool append, CancellationToken stop)
    {
        if (Picked(_rankMode, _modeList) is not { } mode)
            return;
        var season = _rankSeason.Selected > 0 && _rankSeason.Selected <= _seasons.Length ? _seasons[_rankSeason.Selected - 1].Id : "";
        var board = await _backend!.LeaderboardAsync(mode.Key, season, append ? _nextRank : "", stop);
        stop.ThrowIfCancellationRequested();
        if (!append)
            _ranks.Clear();
        foreach (var row in board.Entries)
            _ranks.AddItem($"{row.Rank}  ·  {row.Name}  ·  {row.Wins} 胜");
        if (_ranks.ItemCount == 0)
            _ranks.AddItem("暂无成绩");
        _nextRank = board.NextCursor ?? "";
        _moreRanks.Visible = _nextRank.Length > 0;
    }
}
