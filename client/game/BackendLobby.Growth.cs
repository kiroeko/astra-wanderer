using System.Net;
using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private VBoxContainer _growthPanel = null!;
    private Button _growthMenu = null!;
    private Label _growthSummary = null!;
    private Label _growthEquipment = null!;
    private HBoxContainer _growthEquipmentControls = null!;
    private OptionButton _growthSlot = null!;
    private OptionButton _growthItem = null!;
    private Button _equipGrowthItem = null!;
    private Button _unequipGrowthItem = null!;
    private Button _upgradeGrowthItem = null!;
    private HBoxContainer _growthAcquisitionControls = null!;
    private OptionButton _growthAcquisition = null!;
    private Button _acquireGrowthCharacter = null!;
    private HBoxContainer _constellationControls = null!;
    private Label _constellationMaterial = null!;
    private Button _increaseConstellation = null!;
    private HBoxContainer _growthExperienceControls = null!;
    private OptionButton _growthExperienceMaterial = null!;
    private Button _useGrowthExperience = null!;
    private Button _retryGrowth = null!;
    private bool _showGrowth;
    private BackendGrowth? _growth;
    private string[] _growthSlots = [];
    private BackendEquipmentOption[] _growthItems = [];
    private readonly Dictionary<string, PendingGrowth> _pendingGrowth = [];

    private enum GrowthAction { Equipment, EquipmentUpgrade, Acquire, Constellation, Experience }

    private sealed record PendingGrowth(string Key, GrowthAction Action, string Item = "", string Slot = "", string Name = "",
        long Quantity = 0);

    private void InitializeGrowth()
    {
        _growthMenu = GetNode<Button>("%GrowthMenu");
        _buttons = [.. _buttons, _growthMenu];
        _growthMenu.Pressed += () => Run(OpenGrowthAsync);
        _characters.ItemSelected += _ => UpdateGrowthPanel(_backend?.Session is not null);

        _growthPanel = new VBoxContainer { Name = "CharacterGrowth", Visible = false };
        _growthPanel.AddThemeConstantOverride("separation", 8);
        var content = _message.GetParent();
        content.AddChild(_growthPanel);
        content.MoveChild(_growthPanel, _message.GetIndex());
        _growthSummary = new Label { Name = "GrowthSummary", AutowrapMode = TextServer.AutowrapMode.WordSmart };
        _growthPanel.AddChild(_growthSummary);
        _growthEquipment = new Label { Name = "GrowthEquipment", AutowrapMode = TextServer.AutowrapMode.WordSmart };
        _growthPanel.AddChild(_growthEquipment);

        _growthEquipmentControls = AddRow(_growthPanel);
        _growthSlot = AddPicker(_growthEquipmentControls, "GrowthSlot");
        _growthSlot.CustomMinimumSize = new Vector2(72, 0);
        _growthSlot.SizeFlagsHorizontal = SizeFlags.ShrinkBegin;
        _growthSlot.ItemSelected += _ => ShowGrowthItems();
        _growthItem = AddPicker(_growthEquipmentControls, "GrowthItem");
        _growthItem.ItemSelected += _ => UpdateGrowthActions();
        _equipGrowthItem = AddControlButton(_growthEquipmentControls, "装备", () => Run(stop => EquipGrowthAsync(false, stop)), "EquipGrowthItem");
        _unequipGrowthItem = AddControlButton(_growthEquipmentControls, "卸下", () => Run(stop => EquipGrowthAsync(true, stop)), "UnequipGrowthItem");
        _upgradeGrowthItem = AddControlButton(_growthEquipmentControls, "升级", () => Run(UpgradeGrowthItemAsync), "UpgradeGrowthItem");

        _growthAcquisitionControls = AddRow(_growthPanel);
        _growthAcquisition = AddPicker(_growthAcquisitionControls, "GrowthAcquisition");
        _growthAcquisition.ItemSelected += _ => UpdateGrowthActions();
        _acquireGrowthCharacter = AddControlButton(_growthAcquisitionControls, "获得角色", () => Run(AcquireGrowthAsync), "AcquireGrowthCharacter");

        _constellationControls = AddRow(_growthPanel);
        _constellationMaterial = new Label { Name = "ConstellationMaterial", SizeFlagsHorizontal = SizeFlags.ExpandFill };
        _constellationControls.AddChild(_constellationMaterial);
        _increaseConstellation = AddControlButton(_constellationControls, "提升命座", () => Run(IncreaseConstellationAsync), "IncreaseConstellation");

        _growthExperienceControls = AddRow(_growthPanel);
        _growthExperienceMaterial = AddPicker(_growthExperienceControls, "GrowthExperienceMaterial");
        _growthExperienceMaterial.ItemSelected += _ => UpdateGrowthActions();
        _useGrowthExperience = AddControlButton(_growthExperienceControls, "使用一份", () => Run(UseGrowthExperienceAsync), "UseGrowthExperience");

        var navigation = AddRow(_growthPanel);
        AddControlButton(navigation, "返回", () => { _showGrowth = false; UpdatePanels(); }, "GrowthBack");
        AddControlButton(navigation, "刷新", () => Run(RefreshGrowthAsync), "RefreshGrowth");
        _retryGrowth = AddControlButton(navigation, "重试上次操作", () => Run(RetryGrowthAsync), "RetryGrowth");
        _retryGrowth.Hide();
    }

    private void ResetGrowth()
    {
        _showGrowth = false;
        _growth = null;
        _pendingGrowth.Clear();
    }

    private void UpdateGrowthPanel(bool signedIn)
    {
        _growthMenu.Disabled = _busy || !signedIn || SelectedCharacter() is null;
        _growthPanel.Visible = signedIn && _showGrowth && !_showCommunity;
        if (_growthPanel.Visible)
            UpdateGrowthActions();
    }

    private async Task OpenGrowthAsync(CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character)
            return;
        _showGrowth = true;
        _growth = null;
        _growthSummary.Text = character.Name;
        _growthEquipment.Text = "";
        _growthEquipmentControls.Hide();
        _growthAcquisitionControls.Hide();
        _constellationControls.Hide();
        _growthExperienceControls.Hide();
        UpdatePanels();
        await RefreshGrowthAsync(stop);
    }

    private async Task RefreshGrowthAsync(CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character)
            return;
        var growth = await _backend!.GrowthAsync(character.Id, stop);
        stop.ThrowIfCancellationRequested();
        PresentGrowth(character.Name, growth);
    }

    private void PresentGrowth(string characterName, BackendGrowth growth)
    {
        var previousSlot = Picked(_growthSlot, _growthSlots);
        var previousAcquisition = Picked(_growthAcquisition, _growth?.Acquisitions ?? [])?.Template;
        var previousMaterial = Picked(_growthExperienceMaterial, _growth?.ExperienceMaterials ?? [])?.Key;
        _growth = growth;
        var stats = growth.Stats;
        var charged = growth.ChargedBow ? "　远射蓄力" : "";
        _growthSummary.Text = $"{characterName}　等级 {growth.Level}　经验 {growth.Experience}　命座 {growth.Refinement}/6　好感度 {growth.Favor}\n" +
            $"生命 {stats.MaxHealth}　近战 {stats.AttackDamage}　远程伤害 +{stats.RangedDamageBonus}{charged}";
        var preset = growth.EquipmentPresets.First(item => item.Key == growth.EquipmentPreset);
        var equipped = growth.Equipment.Length == 0 ? "无装备" : string.Join("　",
            growth.Equipment.Select(item => $"{SlotName(item.Slot)} · {item.Name} Lv.{item.Level}"));
        _growthEquipment.Text = $"{preset.Name}配装　{equipped}";

        _growthSlots = growth.Options.Select(option => option.Slot).Concat(growth.Equipment.Select(item => item.Slot))
            .Distinct(StringComparer.Ordinal).ToArray();
        _growthEquipmentControls.Visible = _growthSlots.Length > 0;
        SetOptions(_growthSlot, _growthSlots.Select(SlotName), Array.IndexOf(_growthSlots, previousSlot), "暂无装备槽");
        _growthAcquisitionControls.Visible = growth.Acquisitions.Length > 0;
        SetOptions(_growthAcquisition, growth.Acquisitions.Select(item => item.CopiesReceived > 0
            ? $"{item.Name} · 已获得 {item.CopiesReceived} 次 · {MaterialCost(item.Material, item.Quantity, item.Available)}"
            : $"{item.Name} · {MaterialCost(item.Material, item.Quantity, item.Available)}"),
            Array.FindIndex(growth.Acquisitions, item => item.Template == previousAcquisition), "暂无可获得角色");
        _constellationControls.Visible = growth.Constellation is not null;
        _constellationMaterial.Text = growth.Constellation is { } constellation
            ? $"{constellation.Material} × {constellation.Quantity}"
            : "";
        _growthExperienceControls.Visible = growth.ExperienceMaterials.Length > 0;
        SetOptions(_growthExperienceMaterial, growth.ExperienceMaterials.Select(item => $"{item.Key} × {item.Quantity} · 经验 +{item.Experience}"),
            Array.FindIndex(growth.ExperienceMaterials, item => item.Key == previousMaterial), "暂无经验材料");
        ShowGrowthItems();
    }

    private void ShowGrowthItems()
    {
        var slot = Picked(_growthSlot, _growthSlots);
        var equipped = EquippedItem(slot);
        _growthItems = _growth?.Options.Where(option => option.Slot == slot).ToArray() ?? [];
        SetOptions(_growthItem, _growthItems.Select(item => item.Owned ? $"{item.Name} Lv.{item.Level}" :
            $"{item.Name} · {MaterialCost(item.Material, item.Quantity, item.Available)}"),
            Array.FindIndex(_growthItems, item => item.Item == equipped?.Item), "暂无装备");
        UpdateGrowthActions();
    }

    private void UpdateGrowthActions()
    {
        var character = SelectedCharacter();
        var pending = character is not null && _pendingGrowth.ContainsKey(character.Id);
        var blocked = _busy || pending || _growth is null || _growth.CharacterId != character?.Id;
        var option = Picked(_growthItem, _growthItems);
        var equipped = EquippedItem(Picked(_growthSlot, _growthSlots));
        _equipGrowthItem.Text = option is { Owned: false } ? "制作并装备" : "装备";
        _equipGrowthItem.Disabled = blocked || option is null || !(option.Owned || option.Available) || equipped?.Item == option.Item;
        _unequipGrowthItem.Disabled = blocked || equipped is null;
        _upgradeGrowthItem.Disabled = blocked || option?.Upgrade is not { Available: true };
        _upgradeGrowthItem.TooltipText = option?.Upgrade is { } upgrade ? MaterialCost(upgrade.Material, upgrade.Quantity, upgrade.Available) : "";
        var acquisition = Picked(_growthAcquisition, _growth?.Acquisitions ?? []);
        _acquireGrowthCharacter.Text = acquisition is { CopiesReceived: > 0 } ? "再次获得" : "获得角色";
        _acquireGrowthCharacter.Disabled = blocked || acquisition is not { Available: true };
        _increaseConstellation.Disabled = blocked || _growth?.Constellation is not { Available: true };
        _useGrowthExperience.Disabled = blocked || _growth is { Level: >= 10_000 } ||
            Picked(_growthExperienceMaterial, _growth?.ExperienceMaterials ?? []) is not { Quantity: > 0 };
        _retryGrowth.Visible = pending;
        _retryGrowth.Disabled = _busy;
    }

    private BackendEquippedItem? EquippedItem(string? slot) => _growth?.Equipment.FirstOrDefault(item => item.Slot == slot);

    private Task EquipGrowthAsync(bool remove, CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character || _pendingGrowth.ContainsKey(character.Id) ||
            Picked(_growthSlot, _growthSlots) is not { } slot)
            return Task.CompletedTask;
        var option = Picked(_growthItem, _growthItems);
        if (!remove && option is null)
            return Task.CompletedTask;
        var item = remove ? "" : option!.Item;
        return ApplyGrowthAsync(character, new(Guid.NewGuid().ToString("N"), GrowthAction.Equipment, Item: item, Slot: slot), false, stop);
    }

    private Task AcquireGrowthAsync(CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character || _pendingGrowth.ContainsKey(character.Id) ||
            Picked(_growthAcquisition, _growth?.Acquisitions ?? []) is not { } choice)
            return Task.CompletedTask;
        return ApplyGrowthAsync(character, new(Guid.NewGuid().ToString("N"), GrowthAction.Acquire, Item: choice.Template, Name: choice.Name), false, stop);
    }

    private Task UpgradeGrowthItemAsync(CancellationToken stop) =>
        SelectedCharacter() is { } character && !_pendingGrowth.ContainsKey(character.Id) &&
        Picked(_growthItem, _growthItems) is { InstanceId: { } instance, Upgrade.Available: true }
            ? ApplyGrowthAsync(character, new(Guid.NewGuid().ToString("N"), GrowthAction.EquipmentUpgrade, Item: instance), false, stop)
            : Task.CompletedTask;

    private Task IncreaseConstellationAsync(CancellationToken stop) =>
        SelectedCharacter() is { } character && !_pendingGrowth.ContainsKey(character.Id) &&
        _growth?.Constellation is { Available: true }
            ? ApplyGrowthAsync(character, new(Guid.NewGuid().ToString("N"), GrowthAction.Constellation), false, stop)
            : Task.CompletedTask;

    private Task UseGrowthExperienceAsync(CancellationToken stop)
    {
        if (SelectedCharacter() is not { } character || _pendingGrowth.ContainsKey(character.Id) ||
            Picked(_growthExperienceMaterial, _growth?.ExperienceMaterials ?? []) is not { Quantity: > 0 } material)
            return Task.CompletedTask;
        return ApplyGrowthAsync(character, new(Guid.NewGuid().ToString("N"), GrowthAction.Experience, Item: material.Key, Quantity: 1), false, stop);
    }

    private Task RetryGrowthAsync(CancellationToken stop) =>
        SelectedCharacter() is { } character && _pendingGrowth.TryGetValue(character.Id, out var pending)
            ? ApplyGrowthAsync(character, pending, true, stop) : Task.CompletedTask;

    private async Task ApplyGrowthAsync(BackendCharacter character, PendingGrowth mutation, bool retry, CancellationToken stop)
    {
        _pendingGrowth[character.Id] = mutation;
        var acquiring = mutation.Action == GrowthAction.Acquire;
        var addedCharacter = false;
        string confirmation;
        try
        {
            if (acquiring)
            {
                var receipt = await _backend!.AcquireCharacterAsync(character.Id, mutation.Item, mutation.Key, stop);
                _pendingGrowth.Remove(character.Id);
                addedCharacter = receipt.Created;
                confirmation = receipt.Created ? $"已获得{mutation.Name}。返回后可选择出战。" :
                    $"已到账 {receipt.Item?.Key} × {receipt.Item?.Quantity}。";
                if (receipt.Points > 0)
                    confirmation += $"获得 {receipt.Currency} × {receipt.Points}。";
            }
            else
            {
                var growth = mutation.Action switch
                {
                    GrowthAction.Equipment => await _backend!.EquipAsync(character.Id, mutation.Slot, mutation.Item, mutation.Key, stop),
                    GrowthAction.EquipmentUpgrade => await _backend!.UpgradeEquipmentAsync(character.Id, mutation.Item, mutation.Key, stop),
                    GrowthAction.Constellation => await _backend!.IncreaseConstellationAsync(character.Id, mutation.Key, stop),
                    GrowthAction.Experience => await _backend!.ApplyExperienceMaterialAsync(character.Id, mutation.Item, mutation.Quantity, mutation.Key, stop),
                    _ => throw new InvalidOperationException(),
                };
                _pendingGrowth.Remove(character.Id);
                stop.ThrowIfCancellationRequested();
                PresentGrowth(character.Name, growth);
                confirmation = mutation.Action switch
                {
                    GrowthAction.Experience => $"已使用经验材料，{character.Name}的经验为 {growth.Experience}。",
                    GrowthAction.Constellation => $"{character.Name}的命座已提升至 {growth.Refinement}，下次进房生效。",
                    GrowthAction.EquipmentUpgrade => "装备已升级，下次进房生效。",
                    _ => mutation.Item.Length == 0 ? "已卸下装备，下次进房生效。" : "已更换装备，下次进房生效。",
                };
            }
        }
        catch (BackendException error) when ((int)error.Status < 500 && error.Status is not (HttpStatusCode.RequestTimeout or HttpStatusCode.TooManyRequests))
        {
            _pendingGrowth.Remove(character.Id);
            throw;
        }

        stop.ThrowIfCancellationRequested();
        _message.Text = confirmation;
        try
        {
            if (addedCharacter)
            {
                var characters = await _backend!.CharactersAsync(stop);
                stop.ThrowIfCancellationRequested();
                SetCharacters(characters, character.Id);
            }
            if (acquiring || retry)
                await RefreshGrowthAsync(stop);
        }
        catch (Exception error) when (!stop.IsCancellationRequested && IsBackendError(error))
        {
            _message.Text = $"{confirmation}列表刷新失败，请刷新后查看。";
        }
    }

    private static string MaterialCost(string material, long quantity, bool available) =>
        $"{material} × {quantity}{(available ? "" : "（不足或不可用）")}";

    private static string SlotName(string slot) => slot switch
    {
        "badge" => "徽章",
        "armor" => "护甲",
        "accessory" => "饰品",
        _ => slot,
    };
}
