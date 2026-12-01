using System.Globalization;
using System.Net;
using System.Text.Json;
using Astra.Network;

internal static class AccountProfileChecks
{
    private const string SharedName = "同名星际旅人";

    internal static async Task RunAsync(string entrance, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(25));
        var stop = timeout.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        await CheckPasswordAccountAsync(entrance, worker, stop);
        await CheckGuestAccountAsync(entrance, worker, stop);
        Console.WriteLine("C# account profiles verified across hosts: revision conflicts, saves, both sign-in methods and the active GNS seat.");
    }

    private static async Task CheckPasswordAccountAsync(string entrance, string worker, CancellationToken stop)
    {
        using var first = new BackendClient(entrance);
        using var second = new BackendClient(worker);
        const string originalName = "Profile original";
        const string changedName = "星际领航员";
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await first.RegisterAsync(username, originalName, password, stop: stop);
        await first.LoginAsync(username, password, stop);
        await second.LoginAsync(username, password, stop);
        var originalFirstSession = first.Session!;
        var originalSecondSession = second.Session!;
        var original = await first.AccountAsync(stop);
        if (original.Id != originalFirstSession.Id || original.DisplayName != originalName || original.Username != username ||
            original.Guest || Revision(original) < 1 || await second.AccountAsync(stop) != original)
            throw new InvalidOperationException("The hosts did not agree on the account's initial profile revision.");

        var template = (await first.TemplatesAsync(stop)).First(template => !template.RequiresAcquisition);
        var character = await first.CreateCharacterAsync("Profile character", template.Key, stop);
        var save = await first.WriteStorageAsync("preferences", "profile-rename",
            JsonSerializer.SerializeToElement(new { page = 13 }), stop: stop);
        await ExpectStatusAsync(first.UpdateDisplayNameAsync("bad\tname", original.ProfileRevision, stop), HttpStatusCode.BadRequest);
        await ExpectStatusAsync(first.UpdateDisplayNameAsync(changedName, "not-a-revision", stop), HttpStatusCode.BadRequest);
        if (await first.AccountAsync(stop) != original)
            throw new InvalidOperationException("An invalid profile update changed the player's profile.");

        var changed = await first.UpdateDisplayNameAsync($" \u3000{changedName}  ", original.ProfileRevision, stop);
        ExpectRename(original, changed, changedName);
        ExpectSession(first, originalFirstSession, changedName);
        await ExpectStatusAsync(second.UpdateDisplayNameAsync(SharedName, original.ProfileRevision, stop), HttpStatusCode.Conflict);
        ExpectSession(second, originalSecondSession, originalName);
        if (await second.AccountAsync(stop) != changed)
            throw new InvalidOperationException("The stale update overwrote the new profile or the other host could not read it.");

        var loaded = (await second.CharactersAsync(stop)).Single();
        var stored = await second.ReadStorageAsync(save.Collection, save.Key, stop: stop);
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
            var retried = await second.UpdateDisplayNameAsync(SharedName, changed.ProfileRevision, stop);
            ExpectRename(changed, retried, SharedName);
            ExpectSession(second, originalSecondSession, SharedName);
            var next = await client.NextSnapshotAsync(stop);
            await client.WaitForLocalActorAsync("same actor after remote rename", actor => actor.Id == local.Id, next, stop);
            if (await first.AccountAsync(stop) != retried ||
                await second.UpdateDisplayNameAsync(SharedName, retried.ProfileRevision, stop) != retried)
                throw new InvalidOperationException("The successful retry failed to converge or an unchanged name advanced the revision.");
        }
        finally
        {
            using var cleanup = new CancellationTokenSource(TimeSpan.FromSeconds(4));
            await first.CloseRoomAsync(room.Id, cleanup.Token);
        }
    }

    private static async Task CheckGuestAccountAsync(string entrance, string worker, CancellationToken stop)
    {
        using var first = new BackendClient(entrance);
        using var second = new BackendClient(worker);
        var key = BackendClient.CreateGuestKey();
        await first.LoginGuestAsync(key, "Guest profile", stop);
        var session = first.Session!;
        var original = await first.AccountAsync(stop);
        if (!original.Guest || original.Id != session.Id || original.Username is not null)
            throw new InvalidOperationException("The guest had an invalid initial profile.");
        await second.LoginGuestAsync(key, stop: stop);
        var otherSession = second.Session!;

        // The password account already uses SharedName. Player display names are not login names.
        var changed = await first.UpdateDisplayNameAsync(SharedName, original.ProfileRevision, stop);
        ExpectRename(original, changed, SharedName);
        ExpectSession(first, session, SharedName);
        await ExpectStatusAsync(second.UpdateDisplayNameAsync("Stale guest", original.ProfileRevision, stop), HttpStatusCode.Conflict);
        ExpectSession(second, otherSession, original.DisplayName);
        if (await second.AccountAsync(stop) != changed)
            throw new InvalidOperationException("The second host lost the guest's renamed profile or existing session.");
        await second.LoginGuestAsync(key, stop: stop);
        if (second.Session is not { Guest: true, DisplayName: SharedName } restored || restored.Id != original.Id)
            throw new InvalidOperationException("The guest credential could not reopen the renamed account.");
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
