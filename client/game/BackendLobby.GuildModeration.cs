using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int GuildBanPageSize = 20;
    private const int MaxGuildBanSeconds = 31536000;
    private static readonly char[] GuildAccountSeparators = [' ', '\t', '\r', '\n', ',', '，'];
    private VBoxContainer _guildModeration = null!;
    private HBoxContainer _guildBanTargetRow = null!;
    private Button _toggleGuildModeration = null!, _unbanGuildAccount = null!, _moreGuildBans = null!;
    private OptionButton _guildBanTarget = null!, _guildBanChoices = null!;
    private LineEdit _guildBanAccounts = null!, _guildBanDuration = null!;
    private bool _showGuildModeration;
    private BackendGuildMember[] _guildBanTargets = [];
    private BackendGuildBanPage _guildBans = new([], null);

    private void BuildGuildModeration(VBoxContainer tab, HBoxContainer management)
    {
        _toggleGuildModeration = AddControlButton(management, "公会封禁", () => Run(async stop =>
        {
            _showGuildModeration = !_showGuildModeration;
            await RefreshGuildsAsync(stop);
        }), "ToggleGuildModeration");
        _guildModeration = new VBoxContainer { Name = "GuildModeration", Visible = false };
        _guildModeration.AddThemeConstantOverride("separation", 6);
        tab.AddChild(_guildModeration);

        _guildBanTargetRow = AddRow(_guildModeration);
        _guildBanTarget = AddPicker(_guildBanTargetRow, "GuildBanMembers");
        AddControlButton(_guildBanTargetRow, "填入所选成员账号", AddGuildBanTarget, "AddGuildBanTarget");

        var inputs = AddRow(_guildModeration);
        _guildBanAccounts = AddField(inputs, "GuildBanAccounts", "账号 ID，用逗号分隔", 4352);
        _guildBanDuration = AddField(inputs, "GuildBanDuration", "秒数，0 永久", 8);
        _guildBanDuration.SizeFlagsHorizontal = SizeFlags.Fill;
        _guildBanDuration.CustomMinimumSize = new Vector2(100, 0);
        _guildBanDuration.Text = "0";
        AddControlButton(inputs, "封禁账号", () => Run(BanGuildAccountsAsync), "BanGuildAccounts");

        var list = AddRow(_guildModeration);
        list.AddChild(new Label { Text = "有效封禁" });
        _guildBanChoices = AddPicker(list, "GuildBans");
        _unbanGuildAccount = AddControlButton(list, "解除封禁", () => Run(UnbanGuildAccountAsync), "UnbanGuildAccount");
        _moreGuildBans = AddControlButton(list, "更多", () => Run(LoadMoreGuildBansAsync), "MoreGuildBans");
        PresentGuildModeration(new([], null));
    }

    private void ResetGuildModeration()
    {
        _showGuildModeration = false;
        _guildBanAccounts.Clear();
        _guildBanDuration.Text = "0";
        PresentGuildModeration(new([], null));
    }

    private static string[] GuildBanAccountIDs(string text) =>
        text.Split(GuildAccountSeparators, StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries)
            .Distinct(StringComparer.Ordinal).ToArray();

    private void AddGuildBanTarget()
    {
        if (Picked(_guildBanTarget, _guildBanTargets) is not { } member)
            return;
        var accounts = GuildBanAccountIDs(_guildBanAccounts.Text);
        if (accounts.Contains(member.AccountId, StringComparer.Ordinal))
            return;
        if (accounts.Length >= 64)
        {
            _message.Text = "一次最多封禁 64 个账号。";
            return;
        }
        _guildBanAccounts.Text = string.Join(", ", accounts.Append(member.AccountId));
    }

    private async Task BanGuildAccountsAsync(CancellationToken stop)
    {
        if (_guild is not { } guild)
            return;
        var accounts = GuildBanAccountIDs(_guildBanAccounts.Text);
        if (accounts.Length is < 1 or > 64 || accounts.Any(account => account.Length > 64 ||
            account.Any(character => !char.IsAsciiLetterOrDigit(character) && character is not ('_' or '-' or '.'))))
        {
            _message.Text = "请填写 1 至 64 个有效账号 ID。";
            return;
        }
        if (!int.TryParse(_guildBanDuration.Text.Trim(), out var duration) || duration is < 0 or > MaxGuildBanSeconds)
        {
            _message.Text = "请输入 0 至 31536000 秒。0 表示永久。";
            return;
        }
        await _backend!.BanGuildAccountsAsync(guild.Id, accounts, duration, stop);
        _guildBanAccounts.Clear();
        await RefreshGuildsAsync(stop);
        _message.Text = "已设置公会封禁。";
    }

    private async Task UnbanGuildAccountAsync(CancellationToken stop)
    {
        if (_guild is not { } guild || Picked(_guildBanChoices, _guildBans.Bans) is not { } ban)
            return;
        await _backend!.UnbanGuildAccountAsync(guild.Id, ban.AccountId, stop);
        await RefreshGuildsAsync(stop);
        _message.Text = "已解除公会封禁。";
    }

    private async Task LoadMoreGuildBansAsync(CancellationToken stop)
    {
        if (_guild is not { } guild || string.IsNullOrEmpty(_guildBans.NextCursor))
            return;
        var page = await _backend!.GuildBansAsync(guild.Id, _guildBans.NextCursor, GuildBanPageSize, stop);
        stop.ThrowIfCancellationRequested();
        PresentGuildModeration(page with { Bans = [.. _guildBans.Bans, .. page.Bans] });
    }

    private async Task<BackendGuildBanPage> ReadGuildModerationAsync(BackendClient backend, BackendGuild? guild, bool directory,
        CancellationToken stop)
    {
        if (!_showGuildModeration || guild is null || !ReviewsGuildApplications(guild, backend.Session?.Id))
            return new([], null);
        if (!directory && _guild?.Id == guild.Id && _guildBans.Bans.Length > GuildBanPageSize)
            return _guildBans;
        return await backend.GuildBansAsync(guild.Id, limit: GuildBanPageSize, stop: stop);
    }

    private void PresentGuildModeration(BackendGuildBanPage page)
    {
        var account = _backend?.Session?.Id;
        var canManage = ReviewsGuildApplications(_guild, account);
        _toggleGuildModeration.Visible = canManage;
        if (!canManage)
            _showGuildModeration = false;
        _guildModeration.Visible = _showGuildModeration;
        _toggleGuildModeration.Text = _showGuildModeration ? "收起公会封禁" : "公会封禁";
        var selected = Picked(_guildBanChoices, _guildBans.Bans)?.AccountId;
        _guildBans = page;
        if (!_showGuildModeration)
            return;

        var target = Picked(_guildBanTarget, _guildBanTargets)?.AccountId;
        var isOwner = _guild?.OwnerId == account;
        _guildBanTargets = (_guild?.Members ?? []).Where(member =>
            member.Role != "owner" && member.AccountId != account && (isOwner || member.Role == "member")).ToArray();
        _guildBanTargetRow.Visible = _guildBanTargets.Length > 0;
        SetOptions(_guildBanTarget, _guildBanTargets.Select(member => $"{member.DisplayName} · {member.AccountId}"),
            Array.FindIndex(_guildBanTargets, member => member.AccountId == target), "暂无可选成员");
        SetOptions(_guildBanChoices, page.Bans.Select(GuildBanLabel),
            Array.FindIndex(page.Bans, ban => ban.AccountId == selected), "暂无有效封禁");
        _unbanGuildAccount.Visible = page.Bans.Length > 0;
        _moreGuildBans.Visible = !string.IsNullOrEmpty(page.NextCursor);
    }

    private static string GuildBanLabel(BackendGuildBan ban)
    {
        var account = string.IsNullOrEmpty(ban.DisplayName) ? ban.AccountId : $"{ban.DisplayName} · {ban.AccountId}";
        var expiry = ban.ExpiresAt is { } until ? $"至 {until.LocalDateTime:yyyy-MM-dd HH:mm}" : "永久";
        return $"{account} · {expiry}";
    }
}
