using System.Text.Json;
using Astra.Network;

internal static class BusinessNotificationChecks
{
    internal static async Task RunAsync()
    {
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(15));
        var stop = deadline.Token;
        var input = JsonSerializer.Deserialize<string[]>(await Console.In.ReadLineAsync(stop) ?? "")
            ?? throw new InvalidDataException("Missing notification fixture.");
        if (input.Length != 3)
            throw new InvalidDataException("Invalid notification fixture.");
        using var client = new BackendClient(input[0]);
        await client.LoginAsync(input[1], input[2], stop);
        await using var feed = client.LiveEventsAsync(onlineNotifications: true, stop: stop).GetAsyncEnumerator(stop);
        if (!await feed.MoveNextAsync() || feed.Current is not BackendLiveEvent.Change { Kind: BackendChange.Ready })
            throw new InvalidDataException("The notification subscription did not establish its baseline.");
        Console.WriteLine("NOTICES_READY");
        var inboxChanged = false;
        var receivedOnline = false;
        while (await feed.MoveNextAsync())
        {
            if (feed.Current is BackendLiveEvent.Change { Kind: BackendChange.Notifications })
                inboxChanged = true;
            else if (feed.Current is BackendLiveEvent.OnlineNotifications batch)
            {
                if (batch.Notifications is not [{ Kind: "arrival" } arrival, { Kind: "short_notice" }] ||
                    arrival.Data.GetProperty("format_version").GetInt32() != 1 ||
                    arrival.Data.GetProperty("data").GetProperty("serial").GetRawText() != "9007199254740993123456789")
                    throw new InvalidDataException("The online notice group or numeric data changed.");
                receivedOnline = true;
            }
            if (!inboxChanged || !receivedOnline)
                continue;
            var inbox = await client.NotificationsAsync(unread: false, stop: stop);
            if (inbox is not [{ Kind: "saved_notice" }])
                throw new InvalidDataException("The SDK inbox did not isolate persistent notifications.");
            Console.WriteLine("NOTICES_RECEIVED");
            return;
        }
        throw new EndOfStreamException("The online notification subscription ended before delivery.");
    }
}
