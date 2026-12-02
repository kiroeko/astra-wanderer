using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private Label _bagCapacity = null!;
    private OptionButton _destroyStock = null!;
    private SpinBox _destroyQuantity = null!;
    private ConfirmationDialog _confirmDestroy = null!;
    private (BackendDestroyStock Request, string Account, string Key)? _pendingDestroy;
    private StockChoice[] _stockChoices = [];
    private sealed record StockChoice(string Label, long Quantity, BackendDestroyStock Request);

    private OptionButton _bagMail = null!;
    private Label _mailContents = null!;
    private Button _claimMail = null!;
    private Button _deleteMail = null!;
    private Button _olderMail = null!;
    private BackendInventoryMail[] _inventoryMail = [];

    private void BuildInventoryTools(VBoxContainer tab)
    {
        _bagCapacity = new Label { AutowrapMode = TextServer.AutowrapMode.WordSmart };
        tab.AddChild(_bagCapacity);
        var discard = AddRow(tab);
        _destroyStock = AddPicker(discard, "DestroyStock");
        _destroyQuantity = AddQuantity(discard, "DestroyQuantity", "件", 1, 999);
        _destroyStock.ItemSelected += _ => UpdateDestroyQuantity();
        AddControlButton(discard, "销毁", OfferDestroyStock);
        _confirmDestroy = new ConfirmationDialog { Title = "确认销毁物品", Exclusive = true };
        AddChild(_confirmDestroy);
        _confirmDestroy.GetOkButton().Text = "销毁";
        _confirmDestroy.GetCancelButton().Text = "取消";
        _confirmDestroy.Confirmed += () => Run(DestroyStockAsync);
        _confirmDestroy.Canceled += () => _pendingDestroy = null;

        var mail = AddRow(tab);
        _bagMail = AddPicker(mail, "InventoryMail");
        _bagMail.ItemSelected += _ => ShowSelectedMail();
        AddControlButton(mail, "刷新邮件", () => Run(stop => LoadBackpackMailAsync(false, stop)));
        _olderMail = AddControlButton(mail, "更早的邮件", () => Run(stop => LoadBackpackMailAsync(true, stop)));
        _olderMail.Disabled = true;
        _claimMail = AddControlButton(mail, "领取附件", () => Run(ClaimBackpackMailAsync));
        _deleteMail = AddControlButton(mail, "删除邮件", () => Run(DeleteBackpackMailAsync));
        _mailContents = new Label { AutowrapMode = TextServer.AutowrapMode.WordSmart };
        tab.AddChild(_mailContents);
        ShowSelectedMail();
    }

    private void ResetBackpack()
    {
        _walletBalances.Clear();
        _walletBalances.Hide();
        ShowBackpack(null);
        _pendingDestroy = null;
        _confirmDestroy.Hide();
        _inventoryMail = [];
        _bagMail.Clear();
        _olderMail.Disabled = true;
        ShowSelectedMail();
    }

    private static string CategoryName(string category) => category switch
    {
        "light_cone" => "光锥",
        "relic" => "圣器",
        "important" => "重要物品",
        "material" => "材料",
        "food" => "食物",
        "currency" => "货币",
        _ => category,
    };

    private void ShowBackpack(BackendBackpack? bag)
    {
        var selected = Picked(_destroyStock, _stockChoices)?.Request;
        _stockChoices = bag is null ? [] : bag.Items.Where(item => !item.Protected).Select(item =>
                new StockChoice($"{CategoryName(item.Category)} · {item.Key} × {item.Quantity}", item.Quantity, new(Item: item.Key)))
            .Concat(bag.Equipment.Select(item => new StockChoice($"{CategoryName(item.Category)} · {item.Item} Lv.{item.Level} · {item.Id[..Math.Min(6, item.Id.Length)]}",
                1, new(Equipment: item.Id)))).ToArray();
        _bagCapacity.Text = bag is null ? "" : string.Join("　", bag.Categories.Select(entry =>
            $"{CategoryName(entry.Key)} {entry.Value.Used}/{entry.Value.Limit}"));
        SetOptions(_destroyStock, _stockChoices.Select(item => item.Label),
            Array.FindIndex(_stockChoices, item => item.Request == selected), "无可销毁物品");
        UpdateDestroyQuantity();
    }

    private void UpdateDestroyQuantity()
    {
        _destroyQuantity.MaxValue = Picked(_destroyStock, _stockChoices)?.Quantity ?? 1;
        _destroyQuantity.Editable = _destroyQuantity.MaxValue > 1;
        _destroyQuantity.Value = 1;
    }

    private void OfferDestroyStock()
    {
        if (Picked(_destroyStock, _stockChoices) is not { } item || _backend?.Session is not { } session)
            return;
        var request = item.Request.Item is null ? item.Request : item.Request with { Quantity = (long)_destroyQuantity.Value };
        _pendingDestroy = (request, session.Id, Guid.NewGuid().ToString("N"));
        var description = request.Item is null ? item.Label : $"{request.Item} × {request.Quantity}";
        _confirmDestroy.DialogText = $"销毁 {description}？";
        _confirmDestroy.PopupCentered();
    }

    private async Task DestroyStockAsync(CancellationToken stop)
    {
        if (_pendingDestroy is not { } pending || _backend?.Session?.Id != pending.Account)
            return;
        await ConfirmItemAcquisitionAsync((backend, token) => backend.DestroyStockAsync(pending.Request, pending.Key, token));
        _pendingDestroy = null;
        _message.Text = "物品已销毁。";
        await RefreshItemsAsync(stop);
    }

    private async Task LoadBackpackMailAsync(bool older, CancellationToken stop)
    {
        var before = older && _inventoryMail.Length > 0 ? _inventoryMail[^1].Id : 0;
        var selected = Picked(_bagMail, _inventoryMail)?.Id;
        var page = await _backend!.InventoryMailAsync(before, stop);
        stop.ThrowIfCancellationRequested();
        if (!older || page.Length > 0)
            _inventoryMail = page;
        SetOptions(_bagMail, _inventoryMail.Select(item => $"{item.SentAt.ToLocalTime():MM-dd HH:mm} · {item.Attachments.Length} 种待领附件"),
            Array.FindIndex(_inventoryMail, item => item.Id == selected), "暂无邮件");
        _olderMail.Disabled = page.Length < 50;
        ShowSelectedMail();
    }

    private void ShowSelectedMail()
    {
        var mail = Picked(_bagMail, _inventoryMail);
        var pending = mail is { Attachments.Length: > 0 };
        _mailContents.Text = pending ? string.Join("\n", mail!.Attachments.Select(item =>
            $"{item.Key} × {item.Quantity} · {(item.ExpiresAt is { } expires ? expires.ToLocalTime().ToString("MM-dd HH:mm") + " 到期" : "长期保留")}")) : "";
        _claimMail.Disabled = !pending;
        _deleteMail.Disabled = mail is null || pending;
    }

    private async Task ClaimBackpackMailAsync(CancellationToken stop)
    {
        if (Picked(_bagMail, _inventoryMail) is not { } mail)
            return;
        var key = Guid.NewGuid().ToString("N");
        var claim = await ConfirmItemAcquisitionAsync((backend, token) => backend.ClaimInventoryMailAsync(mail.Id, key, token));
        var status = DescribeDelivery(new(claim.Items, claim.Currencies));
        _message.Text = claim.Remaining is { Length: > 0 } ? $"{status} · 其余附件留在原邮件" : status;
        await RefreshItemsAsync(stop);
        await LoadBackpackMailAsync(false, stop);
    }

    private async Task DeleteBackpackMailAsync(CancellationToken stop)
    {
        if (Picked(_bagMail, _inventoryMail) is not { Attachments.Length: 0 } mail)
            return;
        await _backend!.DeleteInventoryMailAsync(mail.Id, stop);
        await LoadBackpackMailAsync(false, stop);
    }

    internal static string DescribeDelivery(BackendDelivery delivery)
    {
        var items = delivery.Items?.Select(item => $"{item.Key} × {item.Quantity}") ?? [];
        var currencies = delivery.Currencies?.OrderBy(entry => entry.Key)
            .Select(entry => $"{entry.Key} × {entry.Value}") ?? [];
        var credited = string.Join("、", items.Concat(currencies));
        var mailed = string.Join("、", delivery.Mailed?.Select(item => $"{item.Key} × {item.Quantity}") ?? []);
        if (credited.Length == 0 && mailed.Length == 0)
            return "结算完成";
        if (credited.Length == 0)
            return $"已寄邮件 {mailed}";
        return mailed.Length == 0 ? $"已获得 {credited}" : $"已获得 {credited} · 已寄邮件 {mailed}";
    }
}
