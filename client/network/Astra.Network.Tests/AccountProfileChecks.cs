using System.Globalization;
using System.Net;
using System.Net.Http.Headers;
using System.Net.Http.Json;
using System.Text.Json;
using Astra.Network;

internal static class AccountProfileChecks
{
    private const string SharedName = "同名星际旅人";
    private static readonly JsonSerializerOptions WireJson = new(JsonSerializerDefaults.Web)
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower,
    };
    private sealed record PlayerLogin(string Username, string Password);

    internal static async Task RunAsync(string entrance, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(25));
        var stop = timeout.Token;
        var login = JsonSerializer.Deserialize<PlayerLogin>(await Console.In.ReadToEndAsync(stop), WireJson)
            ?? throw new InvalidDataException("The profile fixture player is missing.");
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        await CheckPasswordAccountAsync(entrance, worker, login, stop);
        Console.WriteLine("C# account profiles verified across hosts: revision conflicts, the player save and the active GNS seat.");
    }

    private static async Task CheckPasswordAccountAsync(string entrance, string worker, PlayerLogin login, CancellationToken stop)
    {
        using var first = new BackendClient(entrance);
        using var otherHost = new HttpClient { BaseAddress = new Uri(worker) };
        const string originalName = "Profile original";
        const string changedName = "星际领航员";
        await first.LoginAsync(login.Username, login.Password, stop);
        var originalFirstSession = first.Session!;
        otherHost.DefaultRequestHeaders.Authorization = new AuthenticationHeaderValue("Bearer", originalFirstSession.AccessToken);
        var original = await first.AccountAsync(stop);
        if (original.Id != originalFirstSession.Id || original.DisplayName != originalName || original.Username != login.Username ||
            original.Guest || Revision(original) < 1 ||
            await otherHost.GetFromJsonAsync<BackendAccount>("v1/accounts/me", WireJson, stop) != original)
            throw new InvalidOperationException("The hosts did not agree on the account's initial profile revision.");

        var character = (await first.CharactersAsync(stop)).Single();
        var activeTeam = (await first.FormationsAsync(stop)).Single(team => team.Active);
        var overrideBadge = new Dictionary<string, IReadOnlyDictionary<string, string>>
        {
            [character.Id] = new Dictionary<string, string> { ["badge"] = "" },
        };
        var configured = await first.SaveFormationAsync(activeTeam.Id, activeTeam.Name, activeTeam.CharacterIds, stop, overrideBadge);
        if (configured.EquipmentOverrides is null || !configured.EquipmentOverrides.TryGetValue(character.Id, out var slots) ||
            !slots.TryGetValue("badge", out var badge) || badge != "")
            throw new InvalidOperationException("The current v1 formation lost its explicitly empty equipment slot.");
        var save = await first.WriteStorageAsync("preferences", "profile-rename",
            JsonSerializer.SerializeToElement(new { page = 13 }), stop: stop);
        await ExpectStatusAsync(first.UpdateDisplayNameAsync("bad\tname", original.ProfileRevision, "invalid-name", stop), HttpStatusCode.BadRequest);
        await ExpectStatusAsync(first.UpdateDisplayNameAsync(changedName, "not-a-revision", "invalid-revision", stop), HttpStatusCode.BadRequest);
        if (await first.AccountAsync(stop) != original)
            throw new InvalidOperationException("An invalid profile update changed the player's profile.");

        const string renameRequest = "rename-first";
        var changed = await first.UpdateDisplayNameAsync($" \u3000{changedName}  ", original.ProfileRevision, renameRequest, stop);
        ExpectRename(original, changed, changedName);
        ExpectSession(first, originalFirstSession, changedName);
        if (await first.UpdateDisplayNameAsync(changedName, original.ProfileRevision, renameRequest, stop) != changed)
            throw new InvalidOperationException("An exact rename retry did not return the original receipt.");
        await ExpectStatusAsync(RenameThroughHostAsync(otherHost, SharedName, original.ProfileRevision, "rename-stale", stop), HttpStatusCode.Conflict);
        if (await otherHost.GetFromJsonAsync<BackendAccount>("v1/accounts/me", WireJson, stop) != changed)
            throw new InvalidOperationException("The stale update overwrote the new profile or the other host could not read it.");

        var loaded = (await first.CharactersAsync(stop)).Single();
        var stored = await first.ReadStorageAsync(save.Collection, save.Key, stop: stop);
        if (loaded.Id != character.Id || loaded.Revision != character.Revision ||
            loaded.Save?.Data.GetRawText() != character.Save?.Data.GetRawText() || stored.OwnerId != original.Id ||
            stored.Revision != save.Revision || stored.Value.GetProperty("page").GetInt32() != 13)
            throw new InvalidOperationException("Renaming the account changed the character or saved preferences.");

        var room = await first.CreateRoomAsync("Profile continuity", "arena", true, stop);
        try
        {
            var grant = await first.ReserveAsync(room.Id, character.Id, stop);
            using var client = await RoomTestClient.ConnectAsync(first, grant, TimeSpan.FromSeconds(6), stop);
            var local = await client.WaitForLocalActorAsync("original actor", _ => true, client.Tick, stop);
            var retried = await RenameThroughHostAsync(otherHost, SharedName, changed.ProfileRevision, "rename-second", stop);
            ExpectRename(changed, retried, SharedName);
            var next = await client.NextSnapshotAsync(stop);
            await client.WaitForLocalActorAsync("same actor after remote rename", actor => actor.Id == local.Id, next, stop);
            if (await first.AccountAsync(stop) != retried ||
                await first.UpdateDisplayNameAsync(SharedName, retried.ProfileRevision, "rename-unchanged", stop) != retried)
                throw new InvalidOperationException("The successful retry failed to converge or an unchanged name advanced the revision.");
            ExpectSession(first, originalFirstSession, SharedName);
            await ExpectStatusAsync(first.UpdateDisplayNameAsync("No more cards", retried.ProfileRevision, "rename-exhausted", stop), HttpStatusCode.Conflict);
        }
        finally
        {
            using var cleanup = new CancellationTokenSource(TimeSpan.FromSeconds(4));
            await first.CloseRoomAsync(room.Id, cleanup.Token);
        }
    }

    private static async Task<BackendAccount> RenameThroughHostAsync(HttpClient host, string name, string revision, string request, CancellationToken stop)
    {
        using var message = new HttpRequestMessage(HttpMethod.Patch, "v1/accounts/me")
        {
            Content = JsonContent.Create(new { DisplayName = name, Revision = revision }, options: WireJson),
        };
        message.Headers.Add("Idempotency-Key", request);
        using var reply = await host.SendAsync(message, stop);
        if (!reply.IsSuccessStatusCode)
            throw new BackendException(reply.StatusCode, "rename_failed");
        return await reply.Content.ReadFromJsonAsync<BackendAccount>(WireJson, stop)
            ?? throw new InvalidDataException("The other host returned no account profile.");
    }

    private static long Revision(BackendAccount account)
    {
        if (!long.TryParse(account.ProfileRevision, NumberStyles.None, CultureInfo.InvariantCulture, out var revision) || revision < 1)
            throw new InvalidOperationException("The account profile revision was not a positive decimal string.");
        return revision;
    }

    private static void ExpectRename(BackendAccount before, BackendAccount after, string name)
    {
        if (after != before with { DisplayName = name, ProfileRevision = after.ProfileRevision } || Revision(after) <= Revision(before))
            throw new InvalidOperationException("The profile update did not advance the name alone.");
    }

    private static void ExpectSession(BackendClient api, BackendSession before, string name)
    {
        if (api.Session != before with { DisplayName = name })
            throw new InvalidOperationException("Renaming the profile changed the caller's session or left its cached name stale.");
    }

    private static async Task ExpectStatusAsync(Task request, HttpStatusCode status)
    {
        try { await request; }
        catch (BackendException error) when (error.Status == status) { return; }
        throw new InvalidOperationException($"Expected HTTP {(int)status} from the profile operation.");
    }
}
