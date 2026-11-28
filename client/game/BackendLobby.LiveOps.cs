using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int GuildTab = 5;
    private const int TournamentTab = 6;
    private const int GuildApplicationPageSize = 20;
    private OptionButton _guildChoices = null!, _eventChoices = null!;
    private OptionButton _guildJoinFilter = null!;
    private LineEdit _guildSearch = null!, _guildLanguageFilter = null!;
    private Button _moreGuilds = null!;
    private Label _guildRoster = null!;
    private HBoxContainer _guildManagement = null!, _myApplicationRow = null!, _reviewApplicationRow = null!;
    private OptionButton _myGuildApplicationChoices = null!, _reviewGuildApplicationChoices = null!;
    private Button _joinGuild = null!, _applyGuild = null!, _withdrawApplication = null!,
        _approveApplication = null!, _rejectApplication = null!, _moreMyApplications = null!, _moreReviewApplications = null!,
        _toggleGuildApproval = null!, _clearGuildApprovals = null!;
    private ItemList _eventRanks = null!;
    private Button _moreEvents = null!, _moreEventRanks = null!, _enterTournament = null!;
    private BackendGuild? _guild;
    private BackendGuild[] _guilds = [];
    private (string Search, string Language, bool? Open) _guildFilter = ("", "", null);
    private string? _guildDirectoryNext;
    private BackendGuildApplicationPage _myGuildApplications = new([], null), _reviewGuildApplications = new([], null);
    private readonly HashSet<string> _guildApprovalSelection = new(StringComparer.Ordinal);
    private BackendTournament[] _tournaments = [];
    private string? _tournamentNext, _tournamentRankNext;

    private void BuildGuilds()
    {
        var tab = AddCommunityTab("公会");
        var create = AddRow(tab);
        var guildName = AddField(create, "GuildName", "公会名称", 32);
        var open = new CheckButton { Text = "公开加入", ButtonPressed = true };
        create.AddChild(open);
        AddControlButton(create, "创建公会", () => Run(async stop =>
        {
            await _backend!.CreateGuildAsync(guildName.Text.Trim(), open.ButtonPressed, stop);
            guildName.Clear();
            await RefreshGuildsAsync(stop);
        }), "CreateGuild");
        var search = AddRow(tab);
        _guildSearch = AddField(search, "GuildSearch", "搜索公会名称或 ID", 64);
        _guildLanguageFilter = AddField(search, "GuildLanguageFilter", "语言，如 zh-CN", 35);
        _guildJoinFilter = AddPicker(search, "GuildJoinFilter");
        _guildJoinFilter.AddItem("所有加入方式");
        _guildJoinFilter.AddItem("开放加入");
        _guildJoinFilter.AddItem("申请或邀请");
        AddControlButton(search, "搜索", () => Run(SearchGuildDirectoryAsync), "SearchGuildDirectory");
        var join = AddRow(tab);
        _guildChoices = AddPicker(join, "GuildChoices");
        _guildChoices.ItemSelected += _ => UpdateGuildJoinButtons();
        _joinGuild = AddControlButton(join, "加入公会", () => Run(async stop =>
        {
            if (Picked(_guildChoices, _guilds) is { } guild)
            {
                await _backend!.JoinGuildAsync(guild.Id, stop);
                await RefreshGuildsAsync(stop);
            }
        }), "JoinGuild");
        _applyGuild = AddControlButton(join, "申请加入", () => Run(async stop =>
        {
            if (Picked(_guildChoices, _guilds) is not { Open: false } guild)
                return;
            await _backend!.ApplyToGuildAsync(guild.Id, stop);
            await RefreshGuildsAsync(stop);
            _message.Text = "入会申请已提交。";
        }), "ApplyToGuild");
        AddControlButton(join, "刷新公会", () => Run(RefreshGuildsAsync), "RefreshGuilds");
        _moreGuilds = AddControlButton(join, "更多", () => Run(LoadMoreGuildsAsync), "MoreGuilds");
        _moreGuilds.Disabled = true;
        _guildManagement = AddRow(tab);
        var invitee = AddField(_guildManagement, "GuildInvitee", "玩家账号 ID", 64);
        AddControlButton(_guildManagement, "邀请", () => Run(async stop =>
        {
            if (_guild is { } guild)
            {
                await _backend!.InviteToGuildAsync(guild.Id, invitee.Text.Trim(), stop);
                invitee.Clear();
                _message.Text = "已发出公会邀请。";
            }
        }));
        AddControlButton(_guildManagement, "退出公会", () => Run(async stop =>
        {
            if (_guild is { } guild)
            {
                await _backend!.LeaveGuildAsync(guild.Id, stop);
                await RefreshGuildsAsync(stop);
            }
        }));
        BuildGuildApplicationRows(tab);
        BuildGuildModeration(tab, _guildManagement);
        var roster = new ScrollContainer { SizeFlagsVertical = SizeFlags.ExpandFill };
        _guildRoster = new Label { Name = "GuildRoster", AutowrapMode = TextServer.AutowrapMode.WordSmart,
            SizeFlagsHorizontal = SizeFlags.ExpandFill };
        roster.AddChild(_guildRoster);
        tab.AddChild(roster);
        PresentGuildApplications();
    }

    private void BuildGuildApplicationRows(Container tab)
    {
        _myApplicationRow = AddRow(tab);
        _myApplicationRow.AddChild(new Label { Text = "我的申请" });
        _myGuildApplicationChoices = AddPicker(_myApplicationRow, "MyGuildApplications");
        _withdrawApplication = AddControlButton(_myApplicationRow, "撤回申请", () => Run(async stop =>
        {
            if (Picked(_myGuildApplicationChoices, _myGuildApplications.Applications) is not { } application)
                return;
            await _backend!.WithdrawGuildApplicationAsync(application.GuildId, application.Id, stop);
            await RefreshGuildsAsync(stop);
            _message.Text = "已撤回入会申请。";
        }), "WithdrawGuildApplication");
        _moreMyApplications = AddControlButton(_myApplicationRow, "更多", () => Run(stop => LoadMoreGuildApplicationsAsync(false, stop)));

        _reviewApplicationRow = AddRow(tab);
        _reviewApplicationRow.AddChild(new Label { Text = "入会审批" });
        _reviewGuildApplicationChoices = AddPicker(_reviewApplicationRow, "ReviewGuildApplications");
        _reviewGuildApplicationChoices.ItemSelected += _ => UpdateGuildApprovalButtons();
        _toggleGuildApproval = AddControlButton(_reviewApplicationRow, "选中申请", ToggleGuildApproval, "ToggleGuildApproval");
        _clearGuildApprovals = AddControlButton(_reviewApplicationRow, "清除选择", () =>
        {
            _guildApprovalSelection.Clear();
            SetGuildApplicationChoices(_reviewGuildApplications, true);
            UpdateGuildApprovalButtons();
        });
        _approveApplication = AddControlButton(_reviewApplicationRow, "同意", () => Run(stop => ReviewGuildApplicationAsync(true, stop)),
            "ApproveGuildApplication");
        _rejectApplication = AddControlButton(_reviewApplicationRow, "拒绝", () => Run(stop => ReviewGuildApplicationAsync(false, stop)),
            "RejectGuildApplication");
        _moreReviewApplications = AddControlButton(_reviewApplicationRow, "更多",
            () => Run(stop => LoadMoreGuildApplicationsAsync(true, stop)));
    }

    private async Task ReviewGuildApplicationAsync(bool approve, CancellationToken stop)
    {
        if (Picked(_reviewGuildApplicationChoices, _reviewGuildApplications.Applications) is not { } application)
            return;
        var selected = _guildApprovalSelection.ToArray();
        if (selected.Length == 0)
            await _backend!.DecideGuildApplicationAsync(application.GuildId, application.Id, approve, stop);
        else
            await _backend!.DecideGuildApplicationsAsync(application.GuildId, selected, approve, stop);
        _guildApprovalSelection.Clear();
        await RefreshGuildsAsync(stop);
        _message.Text = approve ? "已通过入会申请。" : "已拒绝入会申请。";
    }

    private void ToggleGuildApproval()
    {
        if (Picked(_reviewGuildApplicationChoices, _reviewGuildApplications.Applications) is not { } application)
            return;
        if (!_guildApprovalSelection.Remove(application.Id))
        {
            if (_guildApprovalSelection.Count == 64)
            {
                _message.Text = "一次最多处理 64 项入会申请。";
                return;
            }
            _guildApprovalSelection.Add(application.Id);
        }
        SetGuildApplicationChoices(_reviewGuildApplications, true);
        UpdateGuildApprovalButtons();
    }

    private async Task LoadMoreGuildApplicationsAsync(bool review, CancellationToken stop)
    {
        var current = review ? _reviewGuildApplications : _myGuildApplications;
        if (string.IsNullOrEmpty(current.NextCursor))
            return;
        var backend = _backend!;
        var page = review && _guild is { } guild
            ? await backend.GuildApplicationsAsync(guild.Id, current.NextCursor, limit: GuildApplicationPageSize, stop: stop)
            : await backend.MyGuildApplicationsAsync(current.NextCursor, limit: GuildApplicationPageSize, stop: stop);
        stop.ThrowIfCancellationRequested();
        var combined = page with { Applications = [.. current.Applications, .. page.Applications] };
        SetGuildApplicationChoices(combined, review);
        PresentGuildApplications();
    }

    private Task RefreshGuildsAsync(CancellationToken stop) => RefreshGuildsAsync(true, stop);

    private async Task RefreshGuildsAsync(bool directory, CancellationToken stop)
    {
        var backend = _backend!;
        var guild = await backend.CurrentGuildAsync(stop);
        var sameGuild = _guild?.Id == guild?.Id;
        BackendGuildApplicationPage outgoing = new([], null), incoming = new([], null);
        if (guild is null)
        {
            outgoing = !directory && sameGuild && _myGuildApplications.Applications.Length > GuildApplicationPageSize
                ? _myGuildApplications : await backend.MyGuildApplicationsAsync(limit: GuildApplicationPageSize, stop: stop);
        }
        if (ReviewsGuildApplications(guild, backend.Session?.Id))
        {
            incoming = !directory && sameGuild && _reviewGuildApplications.Applications.Length > GuildApplicationPageSize
                ? _reviewGuildApplications : await backend.GuildApplicationsAsync(guild!.Id, limit: GuildApplicationPageSize, stop: stop);
        }
        var listed = directory ? await ReadGuildDirectoryAsync(backend, _guildFilter, "", stop) : null;
        var bans = await ReadGuildModerationAsync(backend, guild, directory, stop);
        stop.ThrowIfCancellationRequested();
        if (!ReferenceEquals(backend, _backend) || backend.Session is null ||
            (!directory && (_busy || !PollingCommunity || _community.CurrentTab != GuildTab)))
            return;
        _guild = guild;
        if (listed is not null)
            PresentGuildDirectory(listed.Guilds, listed.NextCursor);
        SetGuildApplicationChoices(outgoing, false);
        SetGuildApplicationChoices(incoming, true);
        PresentGuildApplications();
        PresentGuildModeration(bans);
        _guildRoster.Text = _guild is null ? "尚未加入公会。" : _guild.Name + "\n" +
            string.Join("\n", (_guild.Members ?? []).Select(member => $"{member.DisplayName} · {GuildRole(member.Role)}"));
    }

    private async Task SearchGuildDirectoryAsync(CancellationToken stop)
    {
        bool? open = _guildJoinFilter.Selected switch { 1 => true, 2 => false, _ => null };
        var filter = (_guildSearch.Text.Trim(), _guildLanguageFilter.Text.Trim(), open);
        var page = await ReadGuildDirectoryAsync(_backend!, filter, "", stop);
        stop.ThrowIfCancellationRequested();
        _guildFilter = filter;
        PresentGuildDirectory(page.Guilds, page.NextCursor);
    }

    private async Task LoadMoreGuildsAsync(CancellationToken stop)
    {
        if (_guildDirectoryNext is not { } after)
            return;
        var page = await ReadGuildDirectoryAsync(_backend!, _guildFilter, after, stop);
        stop.ThrowIfCancellationRequested();
        PresentGuildDirectory([.. _guilds, .. page.Guilds], page.NextCursor);
    }

    private static Task<BackendGuildDirectoryPage> ReadGuildDirectoryAsync(BackendClient backend,
        (string Search, string Language, bool? Open) filter, string after, CancellationToken stop) =>
        backend.GuildDirectoryAsync(filter.Search, filter.Language, filter.Open, after: after, stop: stop);

    private void PresentGuildDirectory(BackendGuild[] guilds, string? next)
    {
        var selected = Picked(_guildChoices, _guilds)?.Id;
        _guilds = guilds;
        _guildDirectoryNext = next;
        SetOptions(_guildChoices, _guilds.Select(g => $"{g.Name} · {g.Size} 人 · {(g.Open ? "开放" : "申请或邀请")}"),
            Array.FindIndex(_guilds, g => g.Id == selected), "暂无公会");
        _moreGuilds.Disabled = next is null;
        UpdateGuildJoinButtons();
    }

    private void ResetGuildDirectory()
    {
        _guildFilter = ("", "", null);
        _guildSearch.Clear();
        _guildLanguageFilter.Clear();
        _guildJoinFilter.Select(0);
        PresentGuildDirectory([], null);
    }

    private void SetGuildApplicationChoices(BackendGuildApplicationPage page, bool review)
    {
        var picker = review ? _reviewGuildApplicationChoices : _myGuildApplicationChoices;
        var current = review ? _reviewGuildApplications : _myGuildApplications;
        var selected = Picked(picker, current.Applications)?.Id;
        if (review)
        {
            _guildApprovalSelection.IntersectWith(page.Applications.Select(application => application.Id));
            _reviewGuildApplications = page;
        }
        else
            _myGuildApplications = page;
        var names = page.Applications.Select(application =>
        {
            var name = review ? application.DisplayName : application.GuildName;
            var id = review ? application.AccountId : application.GuildId;
            var label = string.IsNullOrEmpty(name) ? id : name;
            return review && _guildApprovalSelection.Contains(application.Id) ? $"✓ {label}" : label;
        });
        SetOptions(picker, names,
            Array.FindIndex(page.Applications, application => application.Id == selected), "暂无待处理的申请");
    }

    private void PresentGuildApplications()
    {
        _guildManagement.Visible = _guild is not null;
        _myApplicationRow.Visible = _guild is null;
        _reviewApplicationRow.Visible = ReviewsGuildApplications(_guild, _backend?.Session?.Id);
        _withdrawApplication.Visible = _myGuildApplications.Applications.Length > 0;
        _moreMyApplications.Visible = !string.IsNullOrEmpty(_myGuildApplications.NextCursor);
        _moreReviewApplications.Visible = !string.IsNullOrEmpty(_reviewGuildApplications.NextCursor);
        UpdateGuildJoinButtons();
        UpdateGuildApprovalButtons();
    }

    private void UpdateGuildApprovalButtons()
    {
        var selected = Picked(_reviewGuildApplicationChoices, _reviewGuildApplications.Applications);
        var count = _guildApprovalSelection.Count;
        _approveApplication.Visible = _rejectApplication.Visible = _toggleGuildApproval.Visible = selected is not null;
        _clearGuildApprovals.Visible = count > 0;
        _toggleGuildApproval.Text = selected is not null && _guildApprovalSelection.Contains(selected.Id) ? "取消选中" : "选中申请";
        _approveApplication.Text = count == 0 ? "同意" : $"同意 {count} 项";
        _rejectApplication.Text = count == 0 ? "拒绝" : $"拒绝 {count} 项";
    }

    private void UpdateGuildJoinButtons()
    {
        var choice = Picked(_guildChoices, _guilds);
        var canJoin = _guild is null && choice is not null;
        var closed = choice is { Open: false };
        _joinGuild.Visible = canJoin;
        _joinGuild.Text = closed ? "接受邀请" : "加入公会";
        _applyGuild.Visible = canJoin && closed;
    }

    private static bool ReviewsGuildApplications(BackendGuild? guild, string? account) =>
        guild?.Members?.Any(member => member.AccountId == account && member.Role is "owner" or "officer") == true;

    private static string GuildRole(string role) => role switch { "owner" => "会长", "officer" => "干部", _ => "成员" };

    private void BuildTournaments()
    {
        var tab = AddCommunityTab("赛事");
        var row = AddRow(tab);
        _eventChoices = AddPicker(row, "TournamentChoices");
        _eventChoices.ItemSelected += _ => Run(RefreshTournamentBoardAsync);
        _moreEvents = AddControlButton(row, "更早赛程", () => Run(LoadMoreTournamentsAsync), "MoreTournaments");
        _moreEvents.Disabled = true;
        _enterTournament = AddControlButton(row, "报名所选角色", () => Run(async stop =>
        {
            var character = _roomCommunity?.CharacterId ?? SelectedCharacter()?.Id;
            if (character is null || Picked(_eventChoices, _tournaments) is not { CanceledAt: null } campaign)
                return;
            await _backend!.EnterTournamentAsync(campaign.Id, character, stop);
            _message.Text = "已报名赛事。";
            await RefreshTournamentBoardAsync(stop);
        }), "EnterTournament");
        _enterTournament.Disabled = true;
        _eventRanks = new ItemList { Name = "TournamentLeaderboard", SizeFlagsVertical = SizeFlags.ExpandFill };
        tab.AddChild(_eventRanks);
        _moreEventRanks = AddControlButton(AddRow(tab), "更多名次", () => Run(LoadMoreTournamentRanksAsync), "MoreTournamentRanks");
        _moreEventRanks.Disabled = true;
    }

    private async Task RefreshTournamentsAsync(CancellationToken stop)
    {
        await LoadTournamentsAsync(false, stop);
        await RefreshTournamentBoardAsync(stop);
    }

    private Task LoadMoreTournamentsAsync(CancellationToken stop) =>
        _tournamentNext is null ? Task.CompletedTask : LoadTournamentsAsync(true, stop);

    private async Task LoadTournamentsAsync(bool append, CancellationToken stop)
    {
        var selected = Picked(_eventChoices, _tournaments)?.Id;
        var page = await _backend!.TournamentsAsync(after: append ? _tournamentNext! : "", stop: stop);
        _tournamentNext = page.NextCursor;
        _tournaments = append ? [.. _tournaments, .. page.Tournaments] : page.Tournaments;
        _moreEvents.Disabled = _tournamentNext is null;
        SetOptions(_eventChoices, _tournaments.Select(t => t.CanceledAt is not null ? $"{t.Name} · 已取消" :
                $"{t.Name} · {t.EndsAt.LocalDateTime:g} 截止"),
            Array.FindIndex(_tournaments, t => t.Id == selected), "暂无赛事");
    }

    private async Task RefreshTournamentBoardAsync(CancellationToken stop)
    {
        _enterTournament.Disabled = Picked(_eventChoices, _tournaments) is not { CanceledAt: null };
        _eventRanks.Clear();
        _tournamentRankNext = null;
        _moreEventRanks.Disabled = true;
        await LoadTournamentRanksAsync("", stop);
    }

    private Task LoadMoreTournamentRanksAsync(CancellationToken stop) =>
        _tournamentRankNext is { } cursor ? LoadTournamentRanksAsync(cursor, stop) : Task.CompletedTask;

    private async Task LoadTournamentRanksAsync(string cursor, CancellationToken stop)
    {
        if (Picked(_eventChoices, _tournaments) is not { } tournament)
            return;
        var page = await _backend!.TournamentBoardAsync(tournament.Id, cursor, limit: 30, stop: stop);
        _tournamentRankNext = page.NextCursor;
        _moreEventRanks.Disabled = _tournamentRankNext is null;
        foreach (var entry in page.Ranks)
        {
            var result = entry.Score is { } score ? $"{score} 分 · 次分 {entry.SecondaryScore}" : $"{entry.Wins} 胜";
            _eventRanks.AddItem($"{entry.Rank}. {entry.Name} · {result}");
        }
    }
}
