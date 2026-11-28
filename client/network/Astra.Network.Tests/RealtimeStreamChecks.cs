using System.Text.Json;
using Astra.Network;

internal static class RealtimeStreamChecks
{
    internal static async Task RunAsync()
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(20));
        var stop = timeout.Token;
        var fixture = JsonSerializer.Deserialize<string[]>(await Console.In.ReadLineAsync(stop) ?? "")
            ?? throw new InvalidDataException("Missing realtime stream fixture.");
        if (fixture.Length != 4)
            throw new InvalidDataException("Invalid realtime stream fixture.");
        using var client = new BackendClient(fixture[0]);
        await client.LoginAsync(fixture[1], fixture[2], stop);
        await using var feed = client.WatchRealtimeStreamAsync(fixture[3], hidden: true, stop: stop).GetAsyncEnumerator(stop);
        var baseline = await Next<BackendRealtimeStreamUpdate.Snapshot>(feed);
        if (!baseline.Self.Hidden || baseline.Members.Length != 0 || baseline.Cursor != 0 || baseline.Resumed)
            throw new InvalidDataException("A new realtime stream has the wrong SDK baseline.");
        await client.SetRealtimeStreamMemberAsync(baseline.Stream.Id, baseline.Self.Id, "工作中", true, stop);
        var roster = await Next<BackendRealtimeStreamUpdate.Roster>(feed);
        if (roster.Self.Status != "工作中" || roster.Members.Length != 0)
            throw new InvalidDataException("The SDK roster missed its updated member state.");
        Console.WriteLine($"STREAM_READY {baseline.Self.Id}");
        var text = await Next<BackendRealtimeStreamUpdate.Message>(feed);
        if (text.Kind != "position" || text.Delivery != "reliable" || text.Sequence != 1 || text.Text != "旅途\n消息" || text.Data is not null)
            throw new InvalidDataException("The SDK lost the committed UTF-8 stream payload.");
        Console.WriteLine("STREAM_TEXT");
        var binary = await Next<BackendRealtimeStreamUpdate.Message>(feed);
        if (binary.Kind != "position" || binary.Delivery != "latest" || binary.Sequence != 1 || binary.Text is not null ||
            binary.Data is not [0, 255, 10, 13])
            throw new InvalidDataException("The SDK lost the targeted binary stream payload.");
        await client.LeaveRealtimeStreamAsync(baseline.Stream.Id, baseline.Self.Id, stop);
        await Next<BackendRealtimeStreamUpdate.Revoked>(feed);
        if (await feed.MoveNextAsync())
            throw new InvalidDataException("An explicitly left stream kept sending SDK events.");
        Console.WriteLine("STREAM_DONE");
    }

    private static async Task<T> Next<T>(IAsyncEnumerator<BackendRealtimeStreamUpdate> feed) where T : BackendRealtimeStreamUpdate
    {
        if (await feed.MoveNextAsync() && feed.Current is T update)
            return update;
        throw new InvalidDataException($"Expected realtime stream event {typeof(T).Name}.");
    }
}
