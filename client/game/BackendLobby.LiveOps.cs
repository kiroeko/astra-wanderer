using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int GuildTab = 5;
    private const int TournamentTab = 6;
    private OptionButton _guildChoices = null!, _eventChoices = null!;
    private Label _guildRoster = null!;
    private ItemList _eventRanks = null!;
    private BackendGuild? _guild;
    private BackendGuild[] _guilds = [];
    private BackendTournament[] _tournaments = [];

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
        var join = AddRow(tab);
        _guildChoices = AddPicker(join, "GuildChoices");
        AddControlButton(join, "加入公会", () => Run(async stop =>
        {
            if (Picked(_guildChoices, _guilds) is { } guild)
            {
                await _backend!.JoinGuildAsync(guild.Id, stop);
                await RefreshGuildsAsync(stop);
            }
        }));
        var management = AddRow(tab);
        var invitee = AddField(management, "GuildInvitee", "玩家账号 ID", 64);
        AddControlButton(management, "邀请", () => Run(async stop =>
        {
            if (_guild is { } guild)
            {
                await _backend!.InviteToGuildAsync(guild.Id, invitee.Text.Trim(), stop);
                invitee.Clear();
                _message.Text = "已发出公会邀请。";
            }
        }));
        AddControlButton(management, "退出公会", () => Run(async stop =>
        {
            if (_guild is { } guild)
            {
                await _backend!.LeaveGuildAsync(guild.Id, stop);
                await RefreshGuildsAsync(stop);
            }
        }));
        var roster = new ScrollContainer { SizeFlagsVertical = SizeFlags.ExpandFill };
        _guildRoster = new Label { Name = "GuildRoster", AutowrapMode = TextServer.AutowrapMode.WordSmart,
            SizeFlagsHorizontal = SizeFlags.ExpandFill };
        roster.AddChild(_guildRoster);
        tab.AddChild(roster);
    }

    private async Task RefreshGuildsAsync(CancellationToken stop)
    {
        var selected = Picked(_guildChoices, _guilds)?.Id;
        _guild = await _backend!.CurrentGuildAsync(stop);
        _guilds = await _backend.GuildsAsync(stop);
        SetOptions(_guildChoices, _guilds.Select(g => $"{g.Name} · {g.Size} 人 · {(g.Open ? "开放" : "需邀请")}"),
            Array.FindIndex(_guilds, g => g.Id == selected), "暂无公会");
        _guildRoster.Text = _guild is null ? "尚未加入公会。" : _guild.Name + "\n" +
            string.Join("\n", (_guild.Members ?? []).Select(member => $"{member.DisplayName} · {GuildRole(member.Role)}"));
    }

    private static string GuildRole(string role) => role switch { "owner" => "会长", "officer" => "干部", _ => "成员" };

    private void BuildTournaments()
    {
        var tab = AddCommunityTab("赛事");
        var row = AddRow(tab);
        _eventChoices = AddPicker(row, "TournamentChoices");
        _eventChoices.ItemSelected += _ => Run(RefreshTournamentBoardAsync);
        AddControlButton(row, "报名所选角色", () => Run(async stop =>
        {
            var character = _roomCommunity?.CharacterId ?? SelectedCharacter()?.Id;
            if (character is null || Picked(_eventChoices, _tournaments) is not { } campaign)
                return;
            await _backend!.EnterTournamentAsync(campaign.Id, character, stop);
            _message.Text = "已报名赛事。";
            await RefreshTournamentBoardAsync(stop);
        }), "EnterTournament");
        _eventRanks = new ItemList { Name = "TournamentLeaderboard", SizeFlagsVertical = SizeFlags.ExpandFill };
        tab.AddChild(_eventRanks);
    }

    private async Task RefreshTournamentsAsync(CancellationToken stop)
    {
        var selected = Picked(_eventChoices, _tournaments)?.Id;
        _tournaments = await _backend!.TournamentsAsync(stop);
        SetOptions(_eventChoices, _tournaments.Select(t => $"{t.Name} · {t.EndsAt.LocalDateTime:g} 截止"),
            Array.FindIndex(_tournaments, t => t.Id == selected), "暂无赛事");
        await RefreshTournamentBoardAsync(stop);
    }

    private async Task RefreshTournamentBoardAsync(CancellationToken stop)
    {
        _eventRanks.Clear();
        if (Picked(_eventChoices, _tournaments) is not { } tournament)
            return;
        foreach (var entry in await _backend!.TournamentBoardAsync(tournament.Id, stop))
            _eventRanks.AddItem($"{entry.Rank}. {entry.Name} · {entry.Wins} 胜");
    }
}
