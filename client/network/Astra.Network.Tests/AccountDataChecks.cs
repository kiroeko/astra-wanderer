using System.Net;
using System.Text.Json;
using Astra.Network;

internal static class AccountDataChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(32));
        var stop = timeout.Token;
        using var account = new BackendClient(entry);
        using var secondLogin = new BackendClient(worker);
        using var peer = new BackendClient(worker);
        var username = Guid.NewGuid().ToString("N");
        var email = $"{username}@example.test";
        var peerUsername = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await account.RegisterAsync(username, "Account export owner", password, email, stop);
        await peer.RegisterAsync(peerUsername, "Account export peer", password, stop: stop);
        await account.LoginAsync(username, password, stop);
        await secondLogin.LoginAsync(username, password, stop);
        await peer.LoginAsync(peerUsername, password, stop);
        var ownerId = account.Session!.Id;
        var peerId = peer.Session!.Id;

        var playerSave = await account.PlayerSaveAsync(stop);
        var peerSave = await peer.PlayerSaveAsync(stop);
        if (playerSave.WorldId == peerSave.WorldId || playerSave != await secondLogin.PlayerSaveAsync(stop))
            throw new InvalidOperationException("The hosts did not agree on the players' independent saves.");
        await ExpectStatusAsync(account.ListSaveSlotsAsync(stop), HttpStatusCode.NotFound);

        var character = (await account.CharactersAsync(stop)).Single();
        var peerCharacter = (await peer.CharactersAsync(stop)).Single();
        var owned = await account.WriteStorageAsync("preferences", "account-export", JsonSerializer.SerializeToElement(new { stage = 8 }), stop: stop);
        var innocent = await peer.WriteStorageAsync("preferences", "account-export", JsonSerializer.SerializeToElement(new { stage = 72 }), stop: stop);
        var message = $"Own export record {Guid.NewGuid():N}";
        var peerMessage = $"Peer export record {Guid.NewGuid():N}";
        await account.SendChatAsync("world", "global", message, Guid.NewGuid().ToString("N"), stop: stop);
        await peer.SendChatAsync("world", "global", peerMessage, Guid.NewGuid().ToString("N"), stop: stop);

        await ExpectStatusAsync(secondLogin.ExportAccountDataAsync(Guid.NewGuid().ToString("N"), stop), HttpStatusCode.Forbidden,
            "account_proof_rejected");
        var export = await secondLogin.ExportAccountDataAsync(password, stop);
        var profile = export.GetProperty("account");
        var data = export.GetProperty("characters").EnumerateArray().Single();
        var saved = export.GetProperty("storage_objects").EnumerateArray().Single();
        var fullDocument = export.GetRawText();
        if (export.GetProperty("format_version").GetInt32() != 1 || !export.GetProperty("exported_at").TryGetDateTimeOffset(out _) ||
            profile.GetProperty("id").GetString() != ownerId || profile.GetProperty("email").GetString() != email ||
            export.TryGetProperty("save_slots", out _) ||
            export.GetProperty("game_data").GetProperty("player_save").GetProperty("world_id").GetString() != playerSave.WorldId ||
            data.GetProperty("id").GetString() != character.Id || data.GetProperty("save").GetProperty("format_version").GetInt32() != 1 ||
            saved.GetProperty("revision").GetString() != owned.Revision || saved.GetProperty("value").GetProperty("stage").GetInt32() != 8 ||
            !fullDocument.Contains(message, StringComparison.Ordinal) || fullDocument.Contains(peerMessage, StringComparison.Ordinal) ||
            fullDocument.Contains(peerCharacter.Id, StringComparison.Ordinal) || fullDocument.Contains(account.Session.AccessToken, StringComparison.Ordinal))
            throw new InvalidOperationException("The authorized export lost ownership data or exposed unrelated or credential data.");

        var deletionKey = BackendClient.CreateAccountDeletionKey();
        await ExpectStatusAsync(account.DeleteAccountAsync(peerId, password, deletionKey, stop), HttpStatusCode.BadRequest);
        await ExpectStatusAsync(account.DeleteAccountAsync(ownerId, Guid.NewGuid().ToString("N"), deletionKey, stop),
            HttpStatusCode.Forbidden, "account_proof_rejected");
        if ((await account.AccountAsync(stop)).Id != ownerId)
            throw new InvalidOperationException("A rejected deletion proof interrupted the authorized account.");
        var pending = await account.DeleteAccountAsync(ownerId, password, deletionKey, stop);
        if (account.Session is not null)
            throw new InvalidOperationException("The deleting client retained its session.");
        await ExpectStatusAsync(secondLogin.ExportAccountDataAsync(password, stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(secondLogin.LoginAsync(username, password, stop), HttpStatusCode.Unauthorized);
        await ExpectStatusAsync(secondLogin.AccountDeletionAsync(BackendClient.CreateAccountDeletionKey(), stop), HttpStatusCode.NotFound);
        await WaitForDeletionAsync(secondLogin, deletionKey, pending, stop);
        var peerExport = await peer.ExportAccountDataAsync(password, stop);
        if (peerExport.GetProperty("account").GetProperty("id").GetString() != peerId ||
            peerExport.GetProperty("storage_objects").EnumerateArray().Single().GetProperty("revision").GetString() != innocent.Revision)
            throw new InvalidOperationException("Deleting the current account changed an unrelated player's account or save.");

        Console.WriteLine("C# account export, single player save, proof and durable deletion verified across hosts.");
    }

    private static async Task WaitForDeletionAsync(BackendClient remote, string key, BackendAccountDeletion pending, CancellationToken stop)
    {
        if (pending is not { State: "pending", CompletedAt: null } || pending.RequestedAt == default)
            throw new InvalidOperationException("The accepted deletion did not return a pending receipt.");
        while (true)
        {
            var status = await remote.AccountDeletionAsync(key, stop);
            if (status.RequestedAt != pending.RequestedAt)
                throw new InvalidOperationException("The remote deletion receipt did not preserve the original request time.");
            if (status is { State: "complete", CompletedAt: { } completed } && completed >= status.RequestedAt)
                return;
            if (status is not { State: "pending", CompletedAt: null })
                throw new InvalidOperationException("The deletion status returned an invalid state transition.");
            await Task.Delay(TimeSpan.FromSeconds(2), stop);
        }
    }

    private static async Task ExpectStatusAsync(Task request, HttpStatusCode status, string? code = null)
    {
        try { await request; }
        catch (BackendException error) when (error.Status == status && (code is null || error.Code == code)) { return; }
        throw new InvalidOperationException($"Expected HTTP {(int)status} from the account data operation.");
    }
}
