using System.Collections;
using NUnit.Framework;
using UnityEngine;
using UnityEngine.TestTools;

namespace Sample.Tests
{
    public class FrameTests
    {
        [UnityTest]
        public IEnumerator TimeAdvancesAcrossFrames()
        {
            int start = Time.frameCount;
            yield return null;
            yield return null;
            Assert.Greater(Time.frameCount, start);
        }
    }
}
