namespace Brewlet.Tool.Tests;

public sealed class PublishOutputTests
{
    [Fact]
    public void Finds_the_entry_assembly_and_the_package_assets_publish_kept()
    {
        using var layout = new PublishLayout().ConsoleApp();

        var application = PublishOutput.Read(layout.Directory, entry: null);

        Assert.Equal("App.dll", application.EntryAssembly);
        Assert.Equal(
            ["Newtonsoft.Json.dll", "de/Newtonsoft.Json.resources.dll", "runtimes/linux-x64/native/libsample.so"],
            application.PackageFiles.Order(StringComparer.Ordinal));
    }

    [Fact]
    public void Reads_an_aspnetcore_app_with_two_shared_frameworks_and_content()
    {
        using var layout = new PublishLayout()
            .RuntimeConfig("Web", "Microsoft.NETCore.App", "Microsoft.AspNetCore.App")
            .File("Web.dll").File("web.config").File("wwwroot/css/site.css");

        var application = PublishOutput.Read(layout.Directory, entry: null);

        Assert.Equal("Web.dll", application.EntryAssembly);
        Assert.Empty(application.PackageFiles);
    }

    [Fact]
    public void Refuses_a_self_contained_publish()
    {
        using var layout = new PublishLayout().SelfContainedRuntimeConfig("App").File("App.dll");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.Contains("self-contained", refused.Message, StringComparison.Ordinal);
        Assert.Contains("--self-contained false", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Refuses_native_aot_output_and_points_to_native_workloads()
    {
        using var layout = new PublishLayout().File("App").File("App.dbg");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.Contains("Native AOT", refused.Message, StringComparison.Ordinal);
        Assert.Contains("native workload", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Asks_for_entry_when_several_applications_share_the_directory()
    {
        using var layout = new PublishLayout()
            .RuntimeConfig("Api", "Microsoft.NETCore.App").File("Api.dll")
            .RuntimeConfig("Worker", "Microsoft.NETCore.App").File("Worker.dll");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));
        Assert.Contains("Api, Worker", refused.Message, StringComparison.Ordinal);
        Assert.Contains("--entry", refused.Message, StringComparison.Ordinal);

        Assert.Equal("Worker.dll", PublishOutput.Read(layout.Directory, "Worker").EntryAssembly);
        Assert.Equal("Api.dll", PublishOutput.Read(layout.Directory, "Api.dll").EntryAssembly);
    }

    [Theory]
    [InlineData("../App", "not a path")]
    [InlineData("Missing", "No Missing.runtimeconfig.json")]
    public void Refuses_a_bad_entry(string entry, string expected)
    {
        using var layout = new PublishLayout().ConsoleApp();

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, entry));

        Assert.Contains(expected, refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Refuses_a_runtimeconfig_without_its_assembly()
    {
        using var layout = new PublishLayout().RuntimeConfig("App", "Microsoft.NETCore.App");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.Contains("has no App.dll", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Refuses_a_missing_publish_directory()
    {
        var refused = Assert.Throws<ProducerException>(
            () => PublishOutput.Read(Path.Combine(Path.GetTempPath(), Guid.NewGuid().ToString("N")), null));

        Assert.Contains("Publish directory not found", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Refuses_unreadable_json_with_the_file_name()
    {
        using var layout = new PublishLayout().File("App.runtimeconfig.json", "{").File("App.dll");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.Contains("App.runtimeconfig.json is not valid JSON", refused.Message, StringComparison.Ordinal);
    }

    [Theory]
    [InlineData("[]")]
    [InlineData("""{"runtimeOptions": null}""")]
    [InlineData("""{"runtimeOptions": []}""")]
    public void Refuses_a_runtimeconfig_of_the_wrong_shape(string json)
    {
        using var layout = new PublishLayout().File("App.runtimeconfig.json", json).File("App.dll");

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.Contains("App.runtimeconfig.json has no runtimeOptions object", refused.Message, StringComparison.Ordinal);
    }

    [Theory]
    [InlineData("[]")]
    [InlineData("""{"libraries": [], "targets": {}}""")]
    [InlineData("""{"libraries": {"Pkg/1.0.0": {"type": 1}}, "targets": {}}""")]
    [InlineData("""{"libraries": {"Pkg/1.0.0": {"type": "package"}}, "targets": []}""")]
    [InlineData("""{"libraries": {"Pkg/1.0.0": {"type": "package"}}, "targets": {"net10.0": {"Pkg/1.0.0": {"runtime": []}}}}""")]
    public void Refuses_a_deps_file_of_the_wrong_shape_with_the_file_name(string json)
    {
        using var layout = new PublishLayout().RuntimeConfig("App", "Microsoft.NETCore.App").File("App.dll").File("App.deps.json", json);

        var refused = Assert.Throws<ProducerException>(() => PublishOutput.Read(layout.Directory, null));

        Assert.StartsWith("App.deps.json is not a deps file", refused.Message, StringComparison.Ordinal);
    }

    [Fact]
    public void Without_deps_json_everything_stays_with_the_application()
    {
        using var layout = new PublishLayout().RuntimeConfig("App", "Microsoft.NETCore.App").File("App.dll").File("Lib.dll");

        Assert.Empty(PublishOutput.Read(layout.Directory, null).PackageFiles);
    }
}
